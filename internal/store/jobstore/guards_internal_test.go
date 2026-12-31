package jobstore

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/historyshredsvc"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/secret/secrettest"
)

// reserveKey returns the prepared item key of the log version id in acme.
func reserveKey(t *testing.T, id string) secret.PreparedItemKey {
	t.Helper()

	ref, err := job.LogItem(history.Unit{Namespace: "acme", Tool: "opentofu", ID: "unt-1"}, id).KeyRef()
	if err != nil {
		t.Fatalf("key ref: %v", err)
	}

	return secrettest.PreparedKey(t, ref)
}

// fenceOf returns a fence for the namespace ns.
func fenceOf(ns namespace.Name) namespace.Fence {
	var f namespace.Fence
	f.Namespace = ns

	return f
}

// validReserve returns a request that checkLogVersionReserve accepts.
func validReserve(t *testing.T) job.LogVersionReserve {
	t.Helper()

	var p job.LogVersionReserve
	p.Namespace, p.Fence = "acme", fenceOf("acme")
	p.Job, p.From, p.ID, p.Key = "job-1", "jlv-old", "jlv-new", reserveKey(t, "jlv-new")

	return p
}

// TestCountWaitCountsOnlyARelease sends a delay on each end directly to the count.
func TestCountWaitCountsOnlyARelease(t *testing.T) {
	t.Parallel()

	for ev, want := range map[job.Event]int{job.EventRelease: 1, job.EventPhaseFailed: 0, job.EventDelivered: 0} {
		var (
			next job.Job
			c    job.Change
			end  job.OperationEnd
		)

		next.Phases = make([]job.Phase, 1)
		end.Delay, c.Event, c.End = time.Second, ev, &end
		countWait(&next, &c)

		if got := next.Phases[0].Waits; got != want {
			t.Errorf("%s with a delay counts %d waits, want %d", ev, got, want)
		}
	}
}

// TestCheckTargetNameRefusesHostileNames sends each hostile name directly to the
// check of a backup target name.
func TestCheckTargetNameRefusesHostileNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		target string
		ok     bool
	}{
		{"plain name", "backup-1", true},
		{"longest name", strings.Repeat("a", MaxRedactionTargetLength), true},
		{"empty", "", false},
		{"the live target", history.LiveTarget, false},
		{"too long", strings.Repeat("a", MaxRedactionTargetLength+1), false},
		{"line feed", "a\nb", false},
		{"carriage return", "a\rb", false},
		{"nul", "a\x00b", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := checkTargetName(tt.target)
			if tt.ok {
				if err != nil {
					t.Fatalf("checkTargetName = %v, want nil", err)
				}

				return
			}

			if !errors.Is(err, history.ErrInvalidRedaction) {
				t.Fatalf("checkTargetName = %v, want history.ErrInvalidRedaction", err)
			}
		})
	}
}

// TestCheckRedactionPageRefusesBadSizes sends each page size at its limits.
func TestCheckRedactionPageRefusesBadSizes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		limit int
		ok    bool
	}{
		{-1, false}, {0, false}, {1, true}, {MaxRedactionPage, true}, {MaxRedactionPage + 1, false},
	}

	for _, tt := range tests {
		err := CheckRedactionPage(tt.limit)
		if tt.ok && err != nil {
			t.Fatalf("CheckRedactionPage(%d) = %v, want nil", tt.limit, err)
		}

		if !tt.ok && !errors.Is(err, history.ErrInvalidRedaction) {
			t.Fatalf("CheckRedactionPage(%d) = %v, want history.ErrInvalidRedaction", tt.limit, err)
		}
	}
}

// TestFromRedactionRowRefusesHostileBlobKeys sends rows of another version of
// the database, with blob keys that are not valid.
func TestFromRedactionRowRefusesHostileBlobKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		keys string
		ok   bool
	}{
		{"valid keys", `["job/job-1/log/a","b"]`, true},
		{"no keys", `[]`, true},
		{"not JSON", `not json`, false},
		{"not a list", `{"a":"b"}`, false},
		{"empty key", `[""]`, false},
		{"parent segment", `["job/../secret"]`, false},
		{"empty segment", `["job//x"]`, false},
		{"upper case", `["Job/x"]`, false},
		{"second key is bad", `["job/x","../y"]`, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var content, itemKey RedactionRow
			content.ID, content.BlobKeys, content.KeyBlobs = "red-1", tt.keys, "[]"
			itemKey.ID, itemKey.BlobKeys, itemKey.KeyBlobs = "red-1", "[]", tt.keys

			for column, row := range map[string]RedactionRow{"blob_keys": content, "key_blobs": itemKey} {
				_, err := FromRedactionRow(row, nil)
				if (err == nil) != tt.ok {
					t.Errorf("FromRedactionRow with %s error = %v, want ok = %t", column, err, tt.ok)
				}
			}
		})
	}
}

// TestFromRedactionTargetRowRefusesUnknownStates sends a row with a state that
// this server never writes.
func TestFromRedactionTargetRowRefusesUnknownStates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		state string
		ok    bool
	}{
		{string(history.ShredPending), true},
		{string(history.ShredDone), true},
		{"", false},
		{"failed", false},
		{"DONE", false},
	}

	for _, tt := range tests {
		row := ToRedactionTargetRow(
			0, historyshredsvc.PendingTarget("backup-1", time.UnixMilli(1)),
		)
		row.State = tt.state
		if tt.state == string(history.ShredDone) {
			row.DoneAtMs, row.NextTryAtMs = 1, 0
		}

		_, err := FromRedactionTargetRow(row)
		if tt.ok && err != nil {
			t.Fatalf("state %q: error = %v, want nil", tt.state, err)
		}

		if !tt.ok && !errors.Is(err, history.ErrInvalidRedaction) {
			t.Fatalf("state %q: error = %v, want history.ErrInvalidRedaction", tt.state, err)
		}
	}
}

// TestFromRedactionTargetRowRefusesHostileRows sends a row of a database that
// has no checks, for example a damaged backup.
func TestFromRedactionTargetRowRefusesHostileRows(t *testing.T) {
	t.Parallel()

	good := ToRedactionTargetRow(0, historyshredsvc.PendingTarget(history.LiveTarget, time.UnixMilli(1)))
	if _, err := FromRedactionTargetRow(good); err != nil {
		t.Fatalf("a good row: error = %v, want nil", err)
	}

	// A requeued target is pending with no next try and no reason.
	requeued := ToRedactionTargetRow(0, historyshredsvc.PendingTarget(history.LiveTarget, time.Time{}))
	if _, err := FromRedactionTargetRow(requeued); err != nil {
		t.Errorf("a requeued row: error = %v, want nil", err)
	}

	done := good
	done.State, done.DoneAtMs, done.NextTryAtMs = "done", 1000, 0
	if _, err := FromRedactionTargetRow(done); err != nil {
		t.Errorf("a done row: error = %v, want nil", err)
	}

	withReason := good
	withReason.Reason = "unreachable"

	tests := map[string]RedactionTargetRow{
		"an unknown reason": func() RedactionTargetRow {
			row := good
			row.Reason = "AccessDenied"

			return row
		}(),
		"negative failures": func() RedactionTargetRow {
			row := good
			row.Failures = -1

			return row
		}(),
		"a negative count": func() RedactionTargetRow {
			row := good
			row.ErasedCount = -1

			return row
		}(),
		"negative tries": func() RedactionTargetRow {
			row := good
			row.Attempts = -1

			return row
		}(),
		"pending with a done time": func() RedactionTargetRow {
			row := good
			row.DoneAtMs = 1

			return row
		}(),
		"pending with a reason and no next try": func() RedactionTargetRow {
			row := withReason
			row.NextTryAtMs = 0

			return row
		}(),
		"done without a time": func() RedactionTargetRow {
			row := done
			row.DoneAtMs = 0

			return row
		}(),
		"done with a reason": func() RedactionTargetRow {
			row := done
			row.Reason = "unreachable"

			return row
		}(),
		"done with a next try": func() RedactionTargetRow {
			row := done
			row.NextTryAtMs = 1

			return row
		}(),
		"done with a try": func() RedactionTargetRow {
			row := done
			row.TryID = "sht-1"

			return row
		}(),
		"done with failures": func() RedactionTargetRow {
			row := done
			row.Failures = 1

			return row
		}(),
	}

	for name, row := range tests {
		if _, err := FromRedactionTargetRow(row); !errors.Is(err, history.ErrInvalidRedaction) {
			t.Errorf("%s: error = %v, want history.ErrInvalidRedaction", name, err)
		}
	}
}

// TestCheckLogVersionReserveRefusesHostileRequests sends one request for each
// guard, with all other fields valid.
func TestCheckLogVersionReserveRefusesHostileRequests(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(p *job.LogVersionReserve)
		want   error
	}{
		{"valid request", func(*job.LogVersionReserve) {}, nil},
		{
			"fence of another namespace",
			func(p *job.LogVersionReserve) { p.Fence = fenceOf("other") },
			namespace.ErrFenced,
		},
		{"no version to replace", func(p *job.LogVersionReserve) { p.From = "" }, job.ErrInvalid},
		{"ID without the prefix", func(p *job.LogVersionReserve) { p.ID = "x-new" }, job.ErrInvalid},
		{"ID of the replaced version", func(p *job.LogVersionReserve) { p.ID = p.From }, job.ErrInvalid},
		{"no key", func(p *job.LogVersionReserve) { p.Key = secret.PreparedItemKey{} }, job.ErrInvalid},
		{
			"the key of another version",
			func(p *job.LogVersionReserve) { p.Key = reserveKey(t, "jlv-other") },
			secret.ErrInvalidItemRef,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			p := validReserve(t)
			tt.change(&p)

			err := checkLogVersionReserve(&p)
			if tt.want == nil && err != nil || tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("checkLogVersionReserve = %v, want %v", err, tt.want)
			}
		})
	}
}

// validCommit returns a commit that checkLogVersionCommit accepts.
func validCommit() job.LogVersionCommit {
	var c job.LogVersionCommit
	c.Namespace, c.Fence, c.Job, c.From = "acme", fenceOf("acme"), "job-1", "jlv-old"
	c.Next.ID, c.Next.Replaces, c.Next.ClosedAt, c.Next.Chunks = "jlv-new", "jlv-old", time.Unix(1, 0), 1

	var row job.ChunkRow
	row.Confirmed, row.Size, row.BlobKey = true, 1, "job/job-1/log/a"
	c.Chunks, c.Stored = []job.ChunkRow{row}, []blob.Digest{{Size: 2, MD5: [16]byte{1}}}

	return c
}

// TestCheckLogVersionCommitRefusesHostileRequests sends one request for each
// guard, with all other fields valid. The row "fence of another namespace"
// commits a log version of one namespace with the fence of another.
func TestCheckLogVersionCommitRefusesHostileRequests(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(c *job.LogVersionCommit)
		want   error
	}{
		{"valid request", func(*job.LogVersionCommit) {}, nil},
		{
			"fence of another namespace",
			func(c *job.LogVersionCommit) { c.Fence = fenceOf("other") },
			namespace.ErrFenced,
		},
		{"no version to replace", func(c *job.LogVersionCommit) { c.From = "" }, job.ErrInvalid},
		{"next replaces another version", func(c *job.LogVersionCommit) { c.Next.Replaces = "jlv-x" }, job.ErrInvalid},
		{"ID without the prefix", func(c *job.LogVersionCommit) { c.Next.ID = "x-new" }, job.ErrInvalid},
		{"ID of the replaced version", func(c *job.LogVersionCommit) { c.Next.ID = c.From }, job.ErrInvalid},
		{"next is open", func(c *job.LogVersionCommit) { c.Next.ClosedAt = time.Time{} }, job.ErrInvalid},
		{"next is redacted", func(c *job.LogVersionCommit) { c.Next.RedactedAt = time.Unix(2, 0) }, job.ErrInvalid},
		{"fewer rows than chunks", func(c *job.LogVersionCommit) { c.Chunks = nil }, job.ErrInvalid},
		{"no stored bytes", func(c *job.LogVersionCommit) { c.Stored = nil }, job.ErrInvalid},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := validCommit()
			tt.change(&c)

			err := checkLogVersionCommit(&c)
			if tt.want == nil && err != nil || tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("checkLogVersionCommit = %v, want %v", err, tt.want)
			}
		})
	}
}

// TestCheckCommitChunksRefusesHostileRows sends chunk rows that are not
// confirmed, have a negative size or hold a key that is not a blob key.
func TestCheckCommitChunksRefusesHostileRows(t *testing.T) {
	t.Parallel()

	row := func(confirmed bool, size int64, key string) job.ChunkRow {
		var r job.ChunkRow
		r.Confirmed, r.Size, r.BlobKey = confirmed, size, key

		return r
	}

	tests := []struct {
		name   string
		chunks []job.ChunkRow
		ok     bool
	}{
		{"no rows", nil, true},
		{"valid rows", []job.ChunkRow{row(true, 0, "job/j/log/a"), row(true, 5, "job/j/log/b")}, true},
		{"not confirmed", []job.ChunkRow{row(false, 1, "job/j/log/a")}, false},
		{"negative size", []job.ChunkRow{row(true, -1, "job/j/log/a")}, false},
		{"empty key", []job.ChunkRow{row(true, 1, "")}, false},
		{"parent segment", []job.ChunkRow{row(true, 1, "job/../a")}, false},
		{"second row is bad", []job.ChunkRow{row(true, 1, "job/j/log/a"), row(false, 1, "job/j/log/b")}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := checkCommitChunks(tt.chunks)
			if tt.ok && err != nil || !tt.ok && !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("checkCommitChunks = %v, want ok = %t", err, tt.ok)
			}
		})
	}
}

// TestCheckStoredChunksRefusesHostileEntries sends lists for two chunks with a
// wrong count of entries, or with an entry that has no size or no MD5.
func TestCheckStoredChunksRefusesHostileEntries(t *testing.T) {
	t.Parallel()

	good := blob.Digest{Size: 2, MD5: [16]byte{1}}

	tests := []struct {
		name   string
		stored []blob.Digest
		ok     bool
	}{
		{"one entry for each chunk", []blob.Digest{good, good}, true},
		{"no entries", nil, false},
		{"fewer entries than chunks", []blob.Digest{good}, false},
		{"more entries than chunks", []blob.Digest{good, good, good}, false},
		{"no size", []blob.Digest{good, {Size: 0, MD5: [16]byte{1}}}, false},
		{"negative size", []blob.Digest{good, {Size: -1, MD5: [16]byte{1}}}, false},
		{"no MD5", []blob.Digest{good, {Size: 2, MD5: [16]byte{}}}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := checkStoredChunks(2, tt.stored)
			if tt.ok && err != nil || !tt.ok && !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("checkStoredChunks = %v, want ok = %t", err, tt.ok)
			}
		})
	}
}

// TestCheckChunkBlobKeysRefusesBlobsOfOtherJobs sends keys that are not log
// blobs of the job.
func TestCheckChunkBlobKeysRefusesBlobsOfOtherJobs(t *testing.T) {
	t.Parallel()

	row := func(key string) job.ChunkRow {
		var r job.ChunkRow
		r.BlobKey = key

		return r
	}

	tests := []struct {
		name   string
		chunks []job.ChunkRow
		ok     bool
	}{
		{"own log blobs", []job.ChunkRow{row("job/job-1/log/a"), row("job/job-1/log/b")}, true},
		{"log blob of another job", []job.ChunkRow{row("job/job-2/log/a")}, false},
		{"job with the ID as prefix", []job.ChunkRow{row("job/job-10/log/a")}, false},
		{"plan blob of the job", []job.ChunkRow{row("job/job-1/plan/a")}, false},
		{"empty key", []job.ChunkRow{row("")}, false},
		{"second row is bad", []job.ChunkRow{row("job/job-1/log/a"), row("job/job-2/log/b")}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := checkChunkBlobKeys("job-1", tt.chunks)
			if tt.ok && err != nil || !tt.ok && !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("checkChunkBlobKeys = %v, want ok = %t", err, tt.ok)
			}
		})
	}
}

// TestCloneJobSharesNoAttempt checks that a write to an earlier attempt of a copy
// leaves the job that it was made from. Remove the clone of Earlier in clonePhases
// and this test fails.
func TestCloneJobSharesNoAttempt(t *testing.T) {
	t.Parallel()

	var (
		j job.Job
		p job.Phase
		a job.PhaseAttempt
	)

	a.Reason = "stale"
	p.Earlier = []job.PhaseAttempt{a}
	j.Phases = []job.Phase{p}

	next := cloneJob(&j)
	next.Phases[0].Earlier[0].Reason = "changed"

	if got := j.Phases[0].Earlier[0].Reason; got != "stale" {
		t.Fatalf("reason of the first job = %q, want stale", got)
	}
}
