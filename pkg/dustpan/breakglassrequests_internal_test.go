package dustpan

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// refusedEntry is the entry of a refused request of a break-glass session.
func refusedEntry() audit.Entry {
	e := wiringEntry(time.Date(2026, time.December, 21, 12, 0, 0, 0, time.UTC), "session:prn-glass:ses-1")
	e.Subject, e.Action, e.Outcome = "break-glass:ana", session.ActionBreakGlassRequest, audit.OutcomeDenied
	e.Changes = []audit.Change{{Key: "method", Old: nil, New: http.MethodGet, Layer: "", TakesEffect: ""}}

	return e
}

// newRequestAudit returns the recorder over entries, and the log and the count
// of the failed appends.
func newRequestAudit(entries audit.ServerStore) (breakGlassRequestAudit, *bytes.Buffer, *int) {
	logs, failed := &bytes.Buffer{}, new(int)

	return breakGlassRequestAudit{
		entries: entries, limiter: defaultDenialLimiter(), logger: slog.New(slog.NewTextHandler(logs, nil)),
		now: time.Now, onAuditFailure: func() { *failed++ },
	}, logs, failed
}

// TestBreakGlassRequestAppendFails proves that a failed entry of a request
// reaches the caller, writes an ERROR line and counts.
func TestBreakGlassRequestAppendFails(t *testing.T) {
	t.Parallel()

	a, logs, failed := newRequestAudit(&limitAudit{err: errLimitStore, entries: nil, mu: sync.Mutex{}})

	if err := a.record(t.Context(), refusedEntry()); err == nil {
		t.Fatal("record() = nil, want the error of the audit log")
	}

	if *failed != 1 || !strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("failed appends = %d, log = %q, want 1 and an ERROR line", *failed, logs.String())
	}
}

// TestRefusedBreakGlassRequestAppendFails proves that a refused request whose
// entry was not written does not use the entry of the window: the next refused
// request writes it.
func TestRefusedBreakGlassRequestAppendFails(t *testing.T) {
	t.Parallel()

	entries := &limitAudit{err: errLimitStore, entries: nil, mu: sync.Mutex{}}
	a, _, _ := newRequestAudit(entries)

	a.recordRefused(t.Context(), refusedEntry())
	entries.setErr(nil)
	a.recordRefused(t.Context(), refusedEntry())

	if got := entries.stored(); len(got) != 1 {
		t.Fatalf("entries = %d, want the entry of the second request", len(got))
	}
}

// TestBreakGlassRequestsHaveNoLimit proves that each request of a session has
// its own entry, however many there are.
func TestBreakGlassRequestsHaveNoLimit(t *testing.T) {
	t.Parallel()

	entries := &limitAudit{err: nil, entries: nil, mu: sync.Mutex{}}
	a, _, _ := newRequestAudit(entries)

	const requests = 50

	for range requests {
		if err := a.record(t.Context(), refusedEntry()); err != nil {
			t.Fatalf("record() = %v", err)
		}
	}

	if got := len(entries.stored()); got != requests {
		t.Fatalf("entries = %d, want %d", got, requests)
	}
}

// TestShutdownFlushWritesRefusedBreakGlassRequests proves that the flush of a
// server at shutdown writes the count of the refused requests that no entry
// carries yet.
func TestShutdownFlushWritesRefusedBreakGlassRequests(t *testing.T) {
	t.Parallel()

	cfg, flush := newGiveBackFlushServer(t)

	key := denylimit.Key{
		Principal: "break-glass:ana", Action: session.ActionBreakGlassRequest, Kind: "session",
		Scope: string(audit.ServerScope),
	}
	for range 3 {
		cfg.breakGlassRequestLimiter.Allow(key)
	}

	flush(t.Context())

	chain, isChain := cfg.namespaceStore.(audit.ChainStore)
	if !isChain {
		t.Fatalf("the namespace store %T keeps no audit chain", cfg.namespaceStore)
	}

	last, ok, err := chain.LastEntry(t.Context(), audit.ServerScope)
	if err != nil || !ok {
		t.Fatalf("LastEntry = %v, %v", ok, err)
	}

	if last.Subject != "break-glass:ana" || last.Action != session.ActionBreakGlassRequest ||
		last.Outcome != audit.OutcomeDenied || len(last.Changes) != 1 || last.Changes[0].Key != suppressedChange ||
		last.Changes[0].New != "2" {
		t.Fatalf("last entry = %+v, want the denied entry with the count 2", last)
	}
}
