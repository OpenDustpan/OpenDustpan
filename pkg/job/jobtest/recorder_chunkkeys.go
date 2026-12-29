package jobtest

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
)

// chunkKeyCases returns the cases of the blob key that the row of a log chunk
// holds: the first confirm wins, the key of a row is checked, and the recorder
// stores each chunk under the key of its attempt.
func chunkKeyCases() []recorderCase {
	return []recorderCase{
		{"chunk keys: the first confirm of a chunk wins and the row keeps its blob key", testChunkConfirmFirstWins},
		{"chunk keys: a confirm with a key that is not an attempt of the chunk is ErrInvalid", testChunkConfirmBadKey},
		{"chunk keys: a chunk the recorder stores has the key of its attempt", testChunkAttemptKey},
		{"chunk keys: a confirm of an attempt outside its time window is refused", testChunkConfirmAttemptWindow},
		{
			"chunk keys: a late repeat of a committed confirm succeeds and keeps the blob",
			testChunkLateRepeatKeepsTheBlob,
		},
	}
}

// reserveFirstChunk reserves chunk 0 of the step prepare with a new log version
// and returns the version.
func reserveFirstChunk(t *testing.T, h RecorderHarness, a *job.Assignment) string {
	t.Helper()

	const content = "x"

	nl := newLogFor(t, h, a)

	ns, err := h.Namespaces.GetNamespace(t.Context(), a.Claim.Fence.Namespace)
	if err != nil {
		t.Fatalf("GetNamespace = %v", err)
	}

	nl.Key, err = h.Sealer.PrepareItemKey(t.Context(), nl.Key.Ref(), ns)
	if err != nil {
		t.Fatalf("PrepareItemKey = %v", err)
	}

	plan, err := h.Records.ReserveLogChunk(
		t.Context(),
		a.Claim,
		stepPrepare,
		job.ChunkReserve{
			Seq:    0,
			SHA256: hashOf(content),
			Size:   int64(len(content)),
			Caps:   nil,
			Newest: time.Time{},
		},
		nl,
	)
	if err != nil {
		t.Fatalf("ReserveLogChunk(0) = %v", err)
	}

	return plan.Version
}

// attemptKey returns the key of an attempt of chunk seq.
func attemptKey(t *testing.T, a *job.Assignment, version string, seq int, attempt string) string {
	t.Helper()

	key, err := job.LogChunkAttemptKey(a.Claim.Job, version, seq, job.LogAttemptIDPrefix+attempt)
	if err != nil {
		t.Fatalf("LogChunkAttemptKey(%q) = %v", attempt, err)
	}

	return key.String()
}

// confirmWith confirms chunk seq of the version with the blob key key, for an
// attempt that starts now.
func confirmWith(t *testing.T, h RecorderHarness, a *job.Assignment, at chunkAt, key string) (bool, error) {
	t.Helper()

	return confirmStarted(t, h, a, chunkAttempt{at: at, key: key, started: time.Now()})
}

// chunkAttempt is one write attempt of a chunk: the chunk, the blob key of
// the attempt and its start time.
type chunkAttempt struct {
	at      chunkAt
	key     string
	started time.Time
}

// confirmStarted confirms the chunk of the attempt c with its blob key and its
// start time.
func confirmStarted(t *testing.T, h RecorderHarness, a *job.Assignment, c chunkAttempt) (bool, error) {
	t.Helper()

	return h.Records.ConfirmLogChunk(t.Context(), a.Claim, job.ChunkConfirm{
		Step: stepPrepare, Version: c.at.version, Seq: c.at.seq, Stored: blob.Digest{Size: 1, MD5: [16]byte{1}},
		BlobKey: c.key, AttemptStartedAt: c.started,
		Counts: proxyrecord.RecordCounts{Allowed: 0, Refused: 0}, Newest: time.Time{},
	})
}

// chunkAt names a chunk of a log version.
type chunkAt struct {
	version string
	seq     int
}

func testChunkConfirmFirstWins(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := logCaseStep(t, h)
	version := reserveFirstChunk(t, h, a)

	first := attemptKey(t, a, version, 0, "first")
	second := attemptKey(t, a, version, 0, "second")

	cases := []struct {
		name string
		key  string
		want bool
	}{
		{"the first attempt wins", first, true},
		{"a second attempt loses", second, false},
		{"the first attempt again is the same confirm", first, true},
		{"the second attempt again loses", second, false},
	}

	for _, tc := range cases {
		won, err := confirmWith(t, h, a, chunkAt{version, 0}, tc.key)
		if err != nil || won != tc.want {
			t.Errorf("%s: ConfirmLogChunk = %v, %v; want %v, nil", tc.name, won, err, tc.want)
		}
	}

	rec, err := h.Records.Log(t.Context(), a.Claim.Fence.Namespace, version)
	if err != nil {
		t.Fatalf("Log = %v", err)
	}

	if !slices.Equal(rec.ChunkKeys, []string{first}) || rec.Log.Chunks != 1 {
		t.Fatalf("log = %d chunks with keys %q; want 1 chunk with key %q", rec.Log.Chunks, rec.ChunkKeys, first)
	}
}

func testChunkConfirmBadKey(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := logCaseStep(t, h)
	version := reserveFirstChunk(t, h, a)

	good := attemptKey(t, a, version, 0, "good")
	base := strings.TrimSuffix(good, "-"+job.LogAttemptIDPrefix+"good")

	cases := []struct {
		name string
		key  string
	}{
		{"the key of another chunk", attemptKey(t, a, version, 1, "good")},
		{"the key of another log version", attemptKey(t, a, job.LogVersionIDPrefix+"other", 0, "good")},
		{"a key with no attempt", base + "-"},
		{"a key with an attempt of another kind", base + "-xyz-good"},
		{"a key with a longer path", good + "/more"},
		{"a key that leaves the log", "job/" + string(a.Claim.Job) + "/log/../log/" + version + "/00000000-jla-good"},
		{"the shared prefix with no attempt", base},
		{"the shared prefix with a suffix", base + "x"},
		{"no key", ""},
		{"a text that is no key", "not a key"},
	}

	for _, tc := range cases {
		won, err := confirmWith(t, h, a, chunkAt{version, 0}, tc.key)
		if !errors.Is(err, job.ErrInvalid) || won {
			t.Errorf("%s: ConfirmLogChunk = %v, %v; want false, ErrInvalid", tc.name, won, err)
		}
	}

	// None of the refusals counted the chunk: the good key still wins.
	if won, err := confirmWith(t, h, a, chunkAt{version, 0}, good); err != nil || !won {
		t.Fatalf("ConfirmLogChunk after the refusals = %v, %v; want true, nil", won, err)
	}
}

func testChunkAttemptKey(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := logCaseStep(t, h)
	mustAppend(t, h, a, 0, "one\n")
	mustAppend(t, h, a, 1, "two\n")
	mustEnd(t, h, a, stepPrepare, 0)

	log := logOf(t, h, a)

	rec, err := h.Records.Log(t.Context(), a.Claim.Fence.Namespace, log.ID)
	if err != nil {
		t.Fatalf("Log = %v", err)
	}

	if len(rec.ChunkKeys) != chunksPair {
		t.Fatalf("chunk keys = %q, want 2", rec.ChunkKeys)
	}

	objects := blobsUnder(t, h, a.Claim.Fence.Namespace)
	held := make([]string, 0, len(objects))

	for _, o := range objects {
		held = append(held, o.Key.String())
	}

	for seq, key := range rec.ChunkKeys {
		if _, err := job.ChunkBlobKey(a.Claim.Job, log.ID, seq, key); err != nil {
			t.Errorf("chunk %d key = %q, %v; want the key of an attempt", seq, key, err)
		}

		if !slices.ContainsFunc(held, func(k string) bool { return strings.HasSuffix(k, key) }) {
			t.Errorf("no blob for the key %q in %q", key, held)
		}
	}

	if got, err := readLog(t, h, log.ID); err != nil || string(got) != "one\ntwo\n" {
		t.Fatalf("OpenLog = %q, %v; want %q", got, err, "one\ntwo\n")
	}
}

// testChunkConfirmAttemptWindow checks that the store refuses the confirm of an
// attempt outside its time window, by the clock of the store, and that the
// refusal counts nothing: the row of the chunk names no blob, so the artifact
// sweep may delete the blob of the attempt. A late repeat of a confirm that
// committed is refused too, and the row keeps its key.
func testChunkConfirmAttemptWindow(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := logCaseStep(t, h)
	version := reserveFirstChunk(t, h, a)
	at := chunkAt{version, 0}

	const margin = time.Minute

	cases := []struct {
		name    string
		attempt string
		started time.Time
	}{
		{"an attempt just past the deadline", "late", time.Now().Add(-blob.AttemptDeadline - margin)},
		{"an attempt older than the grace period", "old", time.Now().Add(-blob.UnnamedGracePeriod - margin)},
		{"an attempt ahead of the clock by more than the skew", "ahead", time.Now().Add(blob.AttemptSkew + margin)},
		{"an attempt with no start time", "zero", time.Time{}},
	}

	for _, tc := range cases {
		c := chunkAttempt{at: at, key: attemptKey(t, a, version, 0, tc.attempt), started: tc.started}

		won, err := confirmStarted(t, h, a, c)
		if won || !errors.Is(err, blob.ErrAttemptExpired) {
			t.Errorf("%s: ConfirmLogChunk = %v, %v; want false, ErrAttemptExpired", tc.name, won, err)
		}
	}

	requireChunkKeys(t, h, a, version, nil)

	good := attemptKey(t, a, version, 0, "good")
	if won, err := confirmWith(t, h, a, at, good); err != nil || !won {
		t.Fatalf("fresh confirm = %v, %v; want true, nil", won, err)
	}

	// A late attempt with another key, after the chunk is counted, is refused.
	other := chunkAttempt{
		at:      at,
		key:     attemptKey(t, a, version, 0, "other"),
		started: time.Now().Add(-blob.UnnamedGracePeriod),
	}
	if won, err := confirmStarted(t, h, a, other); won || !errors.Is(err, blob.ErrAttemptExpired) {
		t.Errorf("late confirm of another attempt = %v, %v; want false, ErrAttemptExpired", won, err)
	}

	requireChunkKeys(t, h, a, version, []string{good})
}

// testChunkLateRepeatKeepsTheBlob checks that a late repeat of a confirm that
// committed with the same blob key answers true, at any age, so the recorder
// keeps the blob that the row names. The row and the blob stay.
func testChunkLateRepeatKeepsTheBlob(t *testing.T, h RecorderHarness) {
	t.Helper()

	a := logCaseStep(t, h)
	version := reserveFirstChunk(t, h, a)
	at := chunkAt{version, 0}
	good := attemptKey(t, a, version, 0, "good")

	ns, err := h.Namespaces.GetNamespace(t.Context(), a.Claim.Fence.Namespace)
	if err != nil {
		t.Fatalf("GetNamespace = %v", err)
	}

	full := blob.Key("namespaces/" + ns.ID.String() + "/" + good)
	if putErr := h.Blobs.Put(t.Context(), full, strings.NewReader("sealed")); putErr != nil {
		t.Fatalf("Put = %v", putErr)
	}

	if won, freshErr := confirmWith(t, h, a, at, good); freshErr != nil || !won {
		t.Fatalf("fresh confirm = %v, %v; want true, nil", won, freshErr)
	}

	late := chunkAttempt{at: at, key: good, started: time.Now().Add(-blob.UnnamedGracePeriod - time.Hour)}
	if won, lateErr := confirmStarted(t, h, a, late); lateErr != nil || !won {
		t.Fatalf("late repeat of the committed confirm = %v, %v; want true, nil", won, lateErr)
	}

	requireChunkKeys(t, h, a, version, []string{good})

	rc, err := h.Blobs.Get(t.Context(), full)
	if err != nil {
		t.Fatalf("the blob that the row names is gone: %v", err)
	}

	if closeErr := rc.Close(); closeErr != nil {
		t.Errorf("close the blob: %v", closeErr)
	}
}

// requireChunkKeys checks that the log version holds exactly the confirmed
// chunks with the blob keys want, in order.
func requireChunkKeys(t *testing.T, h RecorderHarness, a *job.Assignment, version string, want []string) {
	t.Helper()

	rec, err := h.Records.Log(t.Context(), a.Claim.Fence.Namespace, version)
	if err != nil {
		t.Fatalf("Log = %v", err)
	}

	if !slices.Equal(rec.ChunkKeys, want) || rec.Log.Chunks != len(want) {
		t.Fatalf("log = %d chunks with keys %q; want keys %q", rec.Log.Chunks, rec.ChunkKeys, want)
	}
}
