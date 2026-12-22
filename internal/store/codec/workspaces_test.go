package codec_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// TestFromWorkspaceRowReleaseKind proves the read of the record of the last
// release alone: a row whose kind is not normal or forced reads as no record,
// whatever its other columns hold, so it never matches a repeated request. A
// valid kind reads back with each column of the record.
func TestFromWorkspaceRowReleaseKind(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.November, 1, 9, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		kind string
		want workspace.Release
	}{
		{name: "no record", kind: "", want: workspace.NoRelease()},
		{
			name: "normal",
			kind: "normal",
			want: workspace.Release{
				At:     at,
				LockID: "lock-a",
				Holder: "bob",
				By:     "alice",
				Kind:   workspace.ReleaseNormal,
			},
		},
		{
			name: "forced",
			kind: "forced",
			want: workspace.Release{
				At:     at,
				LockID: "lock-a",
				Holder: "bob",
				By:     "alice",
				Kind:   workspace.ReleaseForced,
			},
		},
		{name: "unknown", kind: "expired", want: workspace.NoRelease()},
		{name: "upper case", kind: "Normal", want: workspace.NoRelease()},
		{name: "trailing space", kind: "forced ", want: workspace.NoRelease()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			row := codec.WorkspaceRow{
				Namespace:           "acme",
				NamespaceID:         "",
				Name:                "web",
				ID:                  "ws-1",
				LockID:              "",
				LockHolder:          "",
				LockReason:          "",
				LockTokenID:         "",
				LockJobID:           "",
				CurrentStateVersion: "",
				Revision:            2,
				LockedAtMs:          0,
				CreatedAtMs:         1,
				UpdatedAtMs:         2,
				AllowForcedWrites:   false,
				AllowUnlockedWrites: false,
				LastReleaseLockID:   "lock-a",
				LastReleaseHolder:   "bob",
				LastReleaseBy:       "alice",
				LastReleaseKind:     tc.kind,
				LastReleaseAtMs:     at.UnixMilli(),
			}

			got := codec.FromWorkspaceRow(row).LastRelease
			if !got.At.Equal(tc.want.At) || got.LockID != tc.want.LockID || got.Holder != tc.want.Holder ||
				got.By != tc.want.By || got.Kind != tc.want.Kind {
				t.Fatalf("record = %+v, want %+v", got, tc.want)
			}

			if back := codec.ToWorkspaceRow(codec.FromWorkspaceRow(row)); tc.want.Recorded() && back != row {
				t.Fatalf("round trip = %+v, want %+v", back, row)
			}
		})
	}
}

func TestFromStateVersionRowOriginJob(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		job  string
	}{
		{name: "set", job: "job-1"},
		{name: "empty", job: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			row := codec.StateVersionRow{
				ID:                "sv-1",
				WorkspaceID:       "ws-1",
				Holder:            "alice",
				LockID:            "lock-1",
				Lineage:           "l1",
				Status:            "pending",
				ContentKey:        "",
				UploadDigest:      nil,
				Outputs:           nil,
				MD5:               make([]byte, 16),
				Serial:            1,
				Size:              0,
				Force:             false,
				Sealed:            false,
				RestoredFrom:      "",
				FencedBy:          "",
				UnlockedWrite:     false,
				SensitiveMarks:    nil,
				ClientEncrypted:   nil,
				CreatedAtMs:       1,
				FinalizedAtMs:     0,
				UploadExpiresAtMs: 2,
				OriginJob:         tc.job,
				OriginAttempt:     "op-1/1",
				ReceivedMD5:       nil,
				ReceivedSize:      0,
			}

			got, err := codec.FromStateVersionRow(row)
			if err != nil {
				t.Fatalf("FromStateVersionRow: %v", err)
			}
			if got.Origin.Job != tc.job {
				t.Fatalf("origin job = %q, want %q", got.Origin.Job, tc.job)
			}
			// A row with no job names no attempt, whatever the column holds.
			if got.Origin.Attempt().Known() != (tc.job != "") {
				t.Fatalf("origin attempt = %q of job %q", got.Origin.Attempt(), tc.job)
			}
			if got.Origin.Commit != "" {
				t.Fatalf("origin commit = %q, want empty", got.Origin.Commit)
			}
		})
	}
}

// TestStateVersionRowUploadReceipt proves the upload receipt survives the
// finalize row and the read, that a zero receipt stays zero, and that each
// hostile row fails with ErrCorruptRow. Each hostile row is the removal test of
// its check in FromStateVersionRow.
func TestStateVersionRowUploadReceipt(t *testing.T) {
	t.Parallel()

	const digestSize = 16

	sum := [digestSize]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

	base := func() codec.StateVersionRow {
		return codec.StateVersionRow{
			ID:                "sv-1",
			WorkspaceID:       "ws-1",
			Holder:            "alice",
			LockID:            "lock-1",
			Lineage:           "l1",
			Status:            "finalized",
			ContentKey:        "",
			UploadDigest:      nil,
			Outputs:           nil,
			MD5:               make([]byte, digestSize),
			Serial:            1,
			Size:              4,
			Force:             false,
			Sealed:            false,
			RestoredFrom:      "",
			FencedBy:          "",
			UnlockedWrite:     false,
			SensitiveMarks:    nil,
			ClientEncrypted:   nil,
			CreatedAtMs:       1,
			FinalizedAtMs:     2,
			UploadExpiresAtMs: 2,
			OriginJob:         "",
			OriginAttempt:     "",
			ReceivedMD5:       nil,
			ReceivedSize:      0,
		}
	}

	t.Run("a receipt that differs from MD5 and size survives", func(t *testing.T) {
		t.Parallel()

		var sv workspace.StateVersion
		sv.ID = "sv-1"
		sv.Workspace = "ws-1"
		sv.Status = workspace.StatusFinalized
		sv.ClientEncrypted = workspace.ClientEncryptedNo
		sv.Size = 4
		sv.Received = workspace.UploadReceipt{MD5: sum, Size: 13}

		row, err := codec.FinalizeStateVersionRow(sv)
		if err != nil {
			t.Fatalf("FinalizeStateVersionRow: %v", err)
		}

		got, err := codec.FromStateVersionRow(row)
		if err != nil || got.Received != sv.Received {
			t.Fatalf("receipt = %v, %v; want %v", got.Received, err, sv.Received)
		}
	})

	t.Run("a zero receipt is an empty MD5 and reads back zero", func(t *testing.T) {
		t.Parallel()

		var sv workspace.StateVersion
		sv.ID = "sv-1"
		sv.Workspace = "ws-1"
		sv.Status = workspace.StatusFinalized
		sv.ClientEncrypted = workspace.ClientEncryptedNo

		row, err := codec.FinalizeStateVersionRow(sv)
		if err != nil || len(row.ReceivedMD5) != 0 || row.ReceivedSize != 0 {
			t.Fatalf("row receipt = %x, %d, %v; want empty", row.ReceivedMD5, row.ReceivedSize, err)
		}

		got, err := codec.FromStateVersionRow(row)
		if err != nil || got.Received != (workspace.UploadReceipt{MD5: [digestSize]byte{}, Size: 0}) {
			t.Fatalf("receipt = %v, %v; want zero", got.Received, err)
		}
	})

	hostile := []struct {
		name string
		md5  []byte
		size int64
	}{
		{name: "15-byte MD5", md5: make([]byte, 15), size: 1},
		{name: "17-byte MD5", md5: make([]byte, 17), size: 1},
		{name: "negative size", md5: sum[:], size: -1},
		{name: "empty MD5 with a size", md5: nil, size: 10},
	}

	for _, tc := range hostile {
		t.Run("hostile row: "+tc.name, func(t *testing.T) {
			t.Parallel()

			row := base()
			row.ReceivedMD5 = tc.md5
			row.ReceivedSize = tc.size

			if _, err := codec.FromStateVersionRow(row); !errors.Is(err, codec.ErrCorruptRow) {
				t.Fatalf("error = %v, want ErrCorruptRow", err)
			}
		})
	}
}
