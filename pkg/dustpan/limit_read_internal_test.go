package dustpan

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

// errLimitStore is the error of a store that does not answer.
var errLimitStore = errors.New("the store does not answer: host db.internal")

// limitAudit is an audit.ServerStore that checks each entry as a store does,
// keeps the valid ones and fails each append with err.
type limitAudit struct {
	err     error
	entries []audit.Entry
	mu      sync.Mutex
}

func (a *limitAudit) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.err != nil {
		return audit.Entry{}, a.err
	}

	if err := e.Validate(); err != nil {
		return audit.Entry{}, err
	}

	a.entries = append(a.entries, e)

	return e, nil
}

// setErr makes each later append fail with err, or work for a nil err.
func (a *limitAudit) setErr(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	a.err = err
}

func (a *limitAudit) stored() []audit.Entry {
	a.mu.Lock()
	defer a.mu.Unlock()

	return append([]audit.Entry(nil), a.entries...)
}

// TestBreakGlassLimitFailedRecords proves that the recorder of a failed read
// of the break-glass limit writes one valid audit entry of the kind security
// with the outcome failure, with fixed text and no text of the store error,
// and one ERROR line that holds the error.
func TestBreakGlassLimitFailedRecords(t *testing.T) {
	t.Parallel()

	entries := &limitAudit{err: nil, entries: nil, mu: sync.Mutex{}}
	logs := &bytes.Buffer{}
	at := time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC)

	failed := breakGlassLimitFailedOf(entries, defaultDenialLimiter(), slog.New(slog.NewTextHandler(logs, nil)),
		func() time.Time { return at }, func() { t.Error("the audit append counted as failed") })

	// A canceled request still gets its record: it explains a refusal.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	failed(ctx, errors.Join(session.ErrBreakGlassLimitUnread, errLimitStore))

	got := entries.stored()
	if len(got) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(got))
	}

	e := got[0]
	if e.Namespace != audit.ServerScope || e.Kind != audit.KindSecurity || e.Outcome != audit.OutcomeFailure ||
		e.Action != session.ActionBreakGlassLimitUnread ||
		e.Object != "setting:"+session.SettingBreakGlassMaxLength || !e.At.Equal(at) {
		t.Fatalf("entry = %+v, want the failure entry of the break-glass limit read", e)
	}

	if e.Reason != breakGlassLimitReason || strings.Contains(e.Reason, "db.internal") {
		t.Fatalf("reason = %q, want the fixed text with no text of the store error", e.Reason)
	}

	if !strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), errLimitStore.Error()) {
		t.Fatalf("log = %q, want one ERROR line with the error", logs.String())
	}
}

// TestBreakGlassLimitFailedAppendFails proves that a failed append of the
// entry writes a second ERROR line and counts the failed append.
func TestBreakGlassLimitFailedAppendFails(t *testing.T) {
	t.Parallel()

	entries := &limitAudit{err: errLimitStore, entries: nil, mu: sync.Mutex{}}
	logs := &bytes.Buffer{}
	counted := 0

	failed := breakGlassLimitFailedOf(entries, defaultDenialLimiter(), slog.New(slog.NewTextHandler(logs, nil)),
		time.Now, func() { counted++ })

	failed(t.Context(), session.ErrBreakGlassLimitUnread)

	if counted != 1 {
		t.Fatalf("counted append failures = %d, want 1", counted)
	}

	if n := strings.Count(logs.String(), "level=ERROR"); n != 2 {
		t.Fatalf("ERROR lines = %d, want 2: %q", n, logs.String())
	}
}

// TestBreakGlassLimitFailedReadsGoThroughTheLimiter proves that each request
// of a break-glass session can repeat the failed read, but the audit log gets
// one entry for each window of the limiter. The limiter counts each later
// failed read, and the next entry carries the count, also at shutdown. An
// entry that fails to append gives its write back, so the next failed read
// writes it.
func TestBreakGlassLimitFailedReadsGoThroughTheLimiter(t *testing.T) {
	t.Parallel()

	clock := &limitClock{mu: sync.Mutex{}, at: time.Date(2026, time.December, 18, 12, 0, 0, 0, time.UTC)}
	entries := &limitAudit{err: nil, entries: nil, mu: sync.Mutex{}}
	limiter := denylimit.New(denylimit.Config{
		Window: time.Minute, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: clock.now,
	})
	logs := &bytes.Buffer{}
	rec := breakGlassLimitAudit{
		entries: entries, limiter: limiter, logger: slog.New(slog.NewTextHandler(logs, nil)), now: clock.now,
		onAuditFailure: func() {},
	}

	// A hostile caller repeats a request of a break-glass session 100 times in
	// one window: one entry, and each read keeps its ERROR line.
	for range 100 {
		rec.record(t.Context(), session.ErrBreakGlassLimitUnread)
	}

	wantLimitEntries(t, entries, 1, breakGlassLimitReason)

	if n := strings.Count(logs.String(), "level=ERROR"); n != 100 {
		t.Fatalf("ERROR lines = %d, want 100", n)
	}

	// The next window: its first entry carries the 99 counted reads.
	clock.advance(2 * time.Minute)
	rec.record(t.Context(), session.ErrBreakGlassLimitUnread)
	wantLimitEntries(t, entries, 2, "99 further failed reads")

	// A failed append gives the write back: the next failed read writes the
	// entry with the count of the read whose entry failed.
	clock.advance(2 * time.Minute)
	entries.setErr(errLimitStore)
	rec.record(t.Context(), session.ErrBreakGlassLimitUnread)
	entries.setErr(nil)
	rec.record(t.Context(), session.ErrBreakGlassLimitUnread)
	wantLimitEntries(t, entries, 3, "1 further failed reads")

	// The counts of the open window go out at shutdown.
	rec.record(t.Context(), session.ErrBreakGlassLimitUnread)
	rec.flush(t.Context())
	wantLimitEntries(t, entries, 4, "1 further failed reads")
}

// limitClock is a clock that a test moves.
type limitClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *limitClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.at
}

func (c *limitClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.at = c.at.Add(d)
}

// wantLimitEntries fails t unless entries holds n failure entries of the
// break-glass limit read and the reason of the last one holds reason.
func wantLimitEntries(t *testing.T, entries *limitAudit, n int, reason string) {
	t.Helper()

	got := entries.stored()
	if len(got) != n || !strings.Contains(got[n-1].Reason, reason) {
		t.Fatalf("entries = %+v, want %d entries and a last reason with %q", got, n, reason)
	}

	for i := range got {
		if got[i].Action != session.ActionBreakGlassLimitUnread || got[i].Outcome != audit.OutcomeFailure {
			t.Fatalf("entry = %+v, want the failure entry of the break-glass limit read", got[i])
		}
	}
}

// TestBreakGlassLimitPendingsOfAnotherKeyAreSkipped proves that the writer of
// the counts writes no entry for a count of another key or for an overflow
// count, even when a limiter that another gate shares gives one.
func TestBreakGlassLimitPendingsOfAnotherKeyAreSkipped(t *testing.T) {
	t.Parallel()

	entries := &limitAudit{err: nil, entries: nil, mu: sync.Mutex{}}
	rec := breakGlassLimitAudit{
		entries: entries, limiter: defaultDenialLimiter(), logger: slog.New(slog.DiscardHandler), now: time.Now,
		onAuditFailure: func() {},
	}

	other := breakGlassLimitKey()
	other.Action = "principal:sign-in"

	rec.writePendings(t.Context(), []denylimit.Pending{
		{Key: other, Suppressed: 5, Overflow: false, Network: "", First: ""},
		{
			Key:        denylimit.Key{Principal: "", Action: "", Kind: "", Scope: ""},
			Suppressed: 7, Overflow: true, Network: "", First: "",
		},
		{Key: breakGlassLimitKey(), Suppressed: 3, Overflow: false, Network: "", First: ""},
	})

	got := entries.stored()
	if len(got) != 1 || !strings.Contains(got[0].Reason, "3 further failed reads") {
		t.Fatalf("entries = %+v, want only the count of the key of the failed reads", got)
	}
}

// TestRemovalAlertOffIsLogged proves that a store that keeps no removal log
// turns the removal alert off with a warning line, never in silence.
func TestRemovalAlertOffIsLogged(t *testing.T) {
	t.Parallel()

	logs := &bytes.Buffer{}

	// The store hides every port but namespace.Store, so the removal log,
	// the member count and the outbox are absent.
	st := openClaimStore(t)
	cfg := defaultSettings()
	cfg.namespaceStore = struct{ namespace.Store }{st}
	cfg.logger = slog.New(slog.NewTextHandler(logs, nil))

	wiring, err := removalAlertServiceOf(cfg, nil, &limitAudit{err: nil, entries: nil, mu: sync.Mutex{}})
	if err != nil || wiring.service != nil {
		t.Fatalf("removalAlertServiceOf() = %+v, %v; want no service and no error", wiring, err)
	}

	out := logs.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "removal alert: off") ||
		!strings.Contains(out, "removal_log=false") {
		t.Fatalf("log = %q, want the WARN line of the alert that is off", out)
	}
}

// TestRemovalAlertOnForTheBuiltInStore proves that the built-in store keeps
// every record of the removal alert, so the alert is on and no WARN line is
// written.
func TestRemovalAlertOnForTheBuiltInStore(t *testing.T) {
	t.Parallel()

	logs := &bytes.Buffer{}
	st := openClaimStore(t)
	cfg := defaultSettings()
	cfg.namespaceStore = st
	cfg.sinks.store = st.Notifications()
	cfg.logger = slog.New(slog.NewTextHandler(logs, nil))
	cfg.now = time.Now

	wiring, err := removalAlertServiceOf(cfg, nil, st)
	if err != nil || wiring.service == nil {
		t.Fatalf("removalAlertServiceOf() = %+v, %v; want a service", wiring, err)
	}

	if strings.Contains(logs.String(), "removal alert: off") {
		t.Fatalf("log = %q, want no WARN line", logs.String())
	}
}
