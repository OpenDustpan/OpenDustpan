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

	failed := breakGlassLimitFailedOf(entries, slog.New(slog.NewTextHandler(logs, nil)),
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

	failed := breakGlassLimitFailedOf(entries, slog.New(slog.NewTextHandler(logs, nil)), time.Now,
		func() { counted++ })

	failed(t.Context(), session.ErrBreakGlassLimitUnread)

	if counted != 1 {
		t.Fatalf("counted append failures = %d, want 1", counted)
	}

	if n := strings.Count(logs.String(), "level=ERROR"); n != 2 {
		t.Fatalf("ERROR lines = %d, want 2: %q", n, logs.String())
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
