package codec_test

import (
	"bytes"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/store/codec"
)

// TestDamagedRemoteRunRows sends damaged rows straight to the codec, as if the
// constraints of the schema failed.
func TestDamagedRemoteRunRows(t *testing.T) {
	t.Parallel()

	hash := bytes.Repeat([]byte{7}, 32)
	version := func(change func(r *codec.ConfigVersionRow)) codec.ConfigVersionRow {
		r := codec.ConfigVersionRow{
			ID:                "cv-a",
			WorkspaceID:       "ws-a",
			CreatedBy:         "ada",
			CreatedAtMs:       1,
			Speculative:       true,
			State:             "uploaded",
			UploadDigest:      hash,
			UploadExpiresAtMs: 2,
			UploadedAtMs:      2,
			BodySha256:        hash,
			FileSet:           "sha256:07",
			Reason:            "",
		}
		change(&r)

		return r
	}

	if _, err := codec.ConfigVersionFromRow(version(func(*codec.ConfigVersionRow) {})); err != nil {
		t.Fatalf("good version row: %v", err)
	}

	for name, change := range map[string]func(r *codec.ConfigVersionRow){
		"no digest":                 func(r *codec.ConfigVersionRow) { r.UploadDigest = nil },
		"short digest":              func(r *codec.ConfigVersionRow) { r.UploadDigest = hash[:31] },
		"long digest":               func(r *codec.ConfigVersionRow) { r.UploadDigest = append(bytes.Clone(hash), 1) },
		"short body":                func(r *codec.ConfigVersionRow) { r.BodySha256 = hash[:31] },
		"unknown state":             func(r *codec.ConfigVersionRow) { r.State = "ready" },
		"uploaded with no body":     func(r *codec.ConfigVersionRow) { r.BodySha256 = nil },
		"uploaded with no file set": func(r *codec.ConfigVersionRow) { r.FileSet = "" },
		"uploaded with a reason":    func(r *codec.ConfigVersionRow) { r.Reason = "because" },
		"pending with an upload":    func(r *codec.ConfigVersionRow) { r.State = "pending" },
		"errored with a file set":   func(r *codec.ConfigVersionRow) { r.State, r.Reason = "errored", "because" },
		"errored with no reason":    func(r *codec.ConfigVersionRow) { r.State, r.FileSet = "errored", "" },
	} {
		if got, err := codec.ConfigVersionFromRow(version(change)); !errors.Is(err, codec.ErrRemoteRunRow) ||
			got.ID != "" {
			t.Errorf("%s = %+v, %v, want ErrRemoteRunRow and no version", name, got, err)
		}
	}

	for name, c := range map[string]struct {
		end, reason string
		at          int64
		ok          bool
	}{
		"not ended":              {"", "", 0, true},
		"ended":                  {"errored", "because", 1, true},
		"unknown end":            {"applied", "because", 1, false},
		"end with no reason":     {"canceled", "", 1, false},
		"end with no time":       {"canceled", "because", 0, false},
		"reason with no end":     {"", "because", 0, false},
		"end time with no state": {"", "", 1, false},
	} {
		_, err := codec.RemoteRunFromRow(codec.RemoteRunRow{
			ID: "run-a", WorkspaceID: "ws-a", ConfigurationVersionID: "cv-a", CreatedBy: "ada", CreatedAtMs: 1,
			Message: "", EndState: c.end, Reason: c.reason, EndedAtMs: c.at,
		})
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, codec.ErrRemoteRunRow)) {
			t.Errorf("%s: error %v, want an error: %t", name, err, !c.ok)
		}
	}
}
