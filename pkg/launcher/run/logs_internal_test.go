package run

import (
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestLogSinkRefusesAChunkAboveTheCapOfTheStep proves that the sink never
// sends a chunk above the server bound, and that the step cap stops it.
func TestLogSinkRefusesAChunkAboveTheCapOfTheStep(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.cfg.ChunkSize = protocol.MaxSessionLogChunk * 2

	s := newLogSink(t.Context(), r, "step")
	if s.size != protocol.MaxSessionLogChunk {
		t.Fatalf("chunk size = %d, want the server bound %d", s.size, protocol.MaxSessionLogChunk)
	}

	s.put = func(int, []byte) error {
		t.Fatal("the sink sent a chunk after the step cap")

		return nil
	}
	s.bytes = protocol.MaxLogBytesPerStep

	s.send([]byte("a"))

	if !s.capped {
		t.Fatal("the sink did not reach its cap")
	}
}

// TestLogSinkCutsOutputAtTheChunkBound proves that an output above the bound
// is sent as chunks of at most 65536 bytes, the first of exactly 65536.
func TestLogSinkCutsOutputAtTheChunkBound(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	s := newLogSink(t.Context(), r, "step")

	var sizes []int

	s.put = func(_ int, chunk []byte) error {
		sizes = append(sizes, len(chunk))

		return nil
	}
	s.now = func() time.Time { return time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC) }
	s.wait = func(time.Duration) bool { return true }

	if err := s.add(make([]byte, protocol.MaxSessionLogChunk+1)); err != nil {
		t.Fatalf("add = %v", err)
	}

	s.flush()

	if len(sizes) != 2 || sizes[0] != protocol.MaxSessionLogChunk || sizes[1] != 1 {
		t.Fatalf("chunk sizes = %v, want [%d 1]", sizes, protocol.MaxSessionLogChunk)
	}
}

// TestLogSinkSendsAtMost100ChunksPerSecond proves that the sink waits
// between two chunks so that a step sends at most 100 chunks a second.
func TestLogSinkSendsAtMost100ChunksPerSecond(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	r.cfg.ChunkSize = 1

	s := newLogSink(t.Context(), r, "step")

	clock := time.Date(2026, time.December, 5, 12, 0, 0, 0, time.UTC)
	waits := []time.Duration{}

	s.put = func(int, []byte) error { return nil }
	s.now = func() time.Time { return clock }
	s.wait = func(d time.Duration) bool {
		waits = append(waits, d)
		clock = clock.Add(d)

		return true
	}

	if err := s.add([]byte("abc")); err != nil {
		t.Fatalf("add = %v", err)
	}

	if len(waits) != 2 {
		t.Fatalf("waits = %v, want two waits between three chunks", waits)
	}

	for _, wait := range waits {
		if wait != minChunkEvery {
			t.Fatalf("wait = %v, want %v", wait, minChunkEvery)
		}
	}
}

// TestLogSinkRefusesAChunkWithoutTheClaim proves that the claim check at
// use stops the stream before a chunk leaves the launcher.
func TestLogSinkRefusesAChunkWithoutTheClaim(t *testing.T) {
	t.Parallel()

	tr := newGuardTransport()
	r := guardRun(t, tr, assignmentOf("", ""))
	r.claim = "job-2/plan"

	s := newLogSink(t.Context(), r, "step")
	s.put = func(int, []byte) error {
		t.Fatal("the sink sent a chunk under another claim")

		return nil
	}

	if err := s.add([]byte("a")); err != nil {
		t.Fatalf("add = %v", err)
	}

	s.flush()

	if !r.isLost() {
		t.Fatal("the lost claim is not marked")
	}

	if s.errValue() == nil {
		t.Fatal("the sink kept no error")
	}

	// The claim refusal writes one audit entry with the claim and the step,
	// so removing the refuse call leaves the stream stopped with no record.
	audit, ok := r.audit.(*guardAudit)
	if !ok {
		t.Fatalf("audit type = %T, want *guardAudit", r.audit)
	}

	audit.mu.Lock()
	calls := append([]string(nil), audit.calls...)
	audit.mu.Unlock()

	if len(calls) != 1 {
		t.Fatalf("audit calls = %v, want one refusal of the claim", calls)
	}

	if calls[0] != "job-2/plan step "+claimLostReason {
		t.Fatalf("audit call = %q, want the claim, the step and the reason", calls[0])
	}
}

// TestAFlushShowsNoPartOfASecret flushes the log after each byte, as the timer can.
// No flush sends a part of a secret that is not complete.
func TestAFlushShowsNoPartOfASecret(t *testing.T) {
	t.Parallel()

	r := guardRun(t, newGuardTransport(), assignmentOf("", ""))
	s := newLogSink(t.Context(), r, "step")

	var sent strings.Builder

	s.put = func(_ int, chunk []byte) error {
		sent.Write(chunk)

		return nil
	}
	s.wait = func(time.Duration) bool { return true }

	m := launcher.NewMasker(s.add)
	for _, secret := range []string{"admin", "admin-x9", "x9-tail"} {
		if err := m.Add([]byte(secret)); err != nil {
			t.Fatalf("Add: %v", err)
		}
	}

	const text = "user admin-x9-tail end admin-x"

	const want = "user [masked] end [masked]-x"

	for i := range len(text) {
		if err := m.Mask([]byte(text[i : i+1])); err != nil {
			t.Fatalf("Mask: %v", err)
		}

		s.flush()

		if !strings.HasPrefix(want, sent.String()) {
			t.Fatalf("after %q the log is %q, want a start of %q", text[:i+1], sent.String(), want)
		}
	}

	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s.flush()

	if sent.String() != want {
		t.Errorf("log = %q, want %q", sent.String(), want)
	}
}
