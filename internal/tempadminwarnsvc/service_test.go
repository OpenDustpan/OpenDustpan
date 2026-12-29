package tempadminwarnsvc_test

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/tempadminwarnsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

const subject = "housekeeping:temp-admin-expiry"

var errPort = errors.New("private-canary")

// ports is every port of the job. It asks no policy of its own: allow is the
// count of authorizer calls that it allows, and a negative count allows each.
type ports struct {
	notify.Outbox

	now     time.Time
	records []tempadmin.TempAdmin
	rows    []notify.Notification
	entries []audit.Entry
	fail    string
	appends error
	authErr error
	allow   int
	authz   int
	reads   int
}

func newPorts(records ...tempadmin.TempAdmin) *ports {
	return &ports{
		Outbox: nil, now: time.Date(2026, time.October, 15, 12, 0, 0, 0, time.UTC), records: records, rows: nil,
		entries: nil, fail: "", appends: nil, authErr: identity.ErrDenied, allow: -1, authz: 0, reads: 0,
	}
}

// expiring returns the record of the principal id that ends after left.
func expiring(id string, left time.Duration) tempadmin.TempAdmin {
	end := time.Date(2026, time.October, 15, 12, 0, 0, 0, time.UTC).Add(left)

	return tempadmin.TempAdmin{
		CreatedAt: end.Add(-time.Hour), ExpiresAt: end, EndedAt: time.Time{}, ReviewOpenedAt: time.Time{},
		PrincipalID: id, Subject: "subject-canary", CreatedBy: "maker-canary", Reason: "reason-canary",
	}
}

func (f *ports) Authorize(_ context.Context, p identity.Principal, action identity.Action, obj identity.Object) error {
	f.authz++

	if p.Subject != subject || action != identity.ActionServerExpireTemporaryAdministrators ||
		obj != identity.ServerObject() {
		return identity.ErrDenied
	}

	if f.allow >= 0 && f.authz > f.allow {
		return f.authErr
	}

	return nil
}

func (*ports) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	var none identity.Scope

	return none, identity.ErrDenied
}

func (f *ports) AppendServer(_ context.Context, e audit.Entry) (audit.Entry, error) {
	if f.fail == "audit" {
		return audit.Entry{}, errPort
	}

	f.entries = append(f.entries, e)

	return e, nil
}

func (f *ports) ListLastSiteAdministratorExpiries(
	_ context.Context, now, until time.Time,
) ([]tempadmin.TempAdmin, error) {
	f.reads++

	if f.fail == "list" || !now.Equal(f.now) || !until.Equal(f.now.Add(tempadmin.LastAdministratorWarning)) {
		return nil, errPort
	}

	return f.records, nil
}

func (f *ports) Append(_ context.Context, fence namespace.Fence, ns []notify.Notification) error {
	var zero namespace.Fence
	if f.appends != nil || fence != zero || len(ns) != 1 {
		return errors.Join(f.appends, errPort)
	}

	for i := range f.rows {
		if f.rows[i].DedupeKey == ns[0].DedupeKey {
			return nil
		}
	}

	f.rows = append(f.rows, ns[0])

	return nil
}

func (f *ports) Notification(_ context.Context, _ notify.Scope, id string) (notify.Notification, error) {
	if f.fail == "count" {
		return notify.Notification{}, errPort
	}

	for i := range f.rows {
		if f.rows[i].ID == id {
			return f.rows[i], nil
		}
	}

	return notify.Notification{}, notify.ErrNotFound
}

func (f *ports) config() tempadminwarnsvc.Config {
	purpose, _ := principal.HousekeepingPurposeNamed("temp-admin-expiry")

	return tempadminwarnsvc.Config{
		Records: f, Outbox: f, Principal: principal.Housekeeping(purpose), Authorizer: f, Audit: f,
		Now: func() time.Time { return f.now }, Logger: slog.New(slog.DiscardHandler),
	}
}

func (f *ports) run(t *testing.T) (int, error) {
	t.Helper()

	s, err := tempadminwarnsvc.New(f.config())
	if err != nil {
		t.Fatal(err)
	}

	return s.Run(t.Context())
}

func TestNeedsDependencies(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*tempadminwarnsvc.Config){
		"records":    func(c *tempadminwarnsvc.Config) { c.Records = nil },
		"outbox":     func(c *tempadminwarnsvc.Config) { c.Outbox = nil },
		"authorizer": func(c *tempadminwarnsvc.Config) { c.Authorizer = nil },
		"audit":      func(c *tempadminwarnsvc.Config) { c.Audit = nil },
		"now":        func(c *tempadminwarnsvc.Config) { c.Now = nil },
		"logger":     func(c *tempadminwarnsvc.Config) { c.Logger = nil },
		"principal": func(c *tempadminwarnsvc.Config) {
			var none identity.Principal
			c.Principal = none
		},
	} {
		cfg := newPorts().config()
		change(&cfg)

		if s, err := tempadminwarnsvc.New(cfg); err == nil || s != nil {
			t.Errorf("the service was made with no %s", name)
		}
	}
}

// TestWarnsOnce proves the content of the warning, and that a second run
// writes none.
func TestWarnsOnce(t *testing.T) {
	t.Parallel()

	f := newPorts(expiring("prn-alice", 20*time.Minute))

	for _, want := range []int{1, 0} {
		if got, err := f.run(t); err != nil || got != want {
			t.Fatalf("run = %d, %v, want %d", got, err, want)
		}
	}

	if len(f.rows) != 1 {
		t.Fatalf("warnings = %d, want 1", len(f.rows))
	}

	checkWarning(t, f.rows[0])
}

// checkWarning fails unless n is the warning for prn-alice.
func checkWarning(t *testing.T, n notify.Notification) {
	t.Helper()

	if err := n.Validate(); err != nil {
		t.Fatalf("the warning is not valid: %v", err)
	}

	if n.Type != notify.LastSiteAdministratorExpiring || !n.Scope.IsServer() || n.Severity != notify.SeverityCritical ||
		len(n.Recipients) != 1 || !n.Recipients[0].Admins {
		t.Errorf("warning = %+v, want a critical one for the administrators", n)
	}

	if !strings.Contains(n.Summary, "no other site administrator can sign in") {
		t.Errorf("summary = %q, want the text that names the sign-in", n.Summary)
	}

	want := map[string]string{"principal.id": "prn-alice", "expires-at": "2026-10-15T12:20:00Z"}
	if !maps.Equal(n.Attributes, want) || strings.Contains(n.Summary, "canary") {
		t.Errorf("attributes = %v, summary = %q, want %v and no text of a person", n.Attributes, n.Summary, want)
	}
}

// TestHostileRecords sends records straight to the service that the store
// never returns. The service writes no warning for them, warns for the good
// record, and reports the run as failed.
func TestHostileRecords(t *testing.T) {
	t.Parallel()

	ended := expiring("prn-ended", time.Minute)
	ended.EndedAt = ended.CreatedAt

	for name, bad := range map[string]tempadmin.TempAdmin{
		"line break in the ID": expiring("prn-a\r\nX-Header: 1", time.Minute),
		"empty ID":             expiring("", time.Minute),
		"already ended":        ended,
		"expiry is now":        expiring("prn-now", 0),
		"after the period":     expiring("prn-late", tempadmin.LastAdministratorWarning+time.Millisecond),
	} {
		f := newPorts(bad, expiring("prn-alice", tempadmin.LastAdministratorWarning))

		count, err := f.run(t)
		if err == nil || strings.Contains(err.Error(), "prn-") {
			t.Errorf("%s: error = %v, want one with no text of the record", name, err)
		}

		if count != 1 || len(f.rows) != 1 || f.rows[0].Attributes["principal.id"] != "prn-alice" {
			t.Errorf("%s: run = %d, rows = %+v, want the warning of prn-alice only", name, count, f.rows)
		}
	}
}

func TestDenied(t *testing.T) {
	t.Parallel()

	const refused, undecided = "denied: " + subject + " may not ", "denied: the authorizer could not decide for " + subject

	for _, tc := range []struct {
		authErr error
		name    string
		reason  string
		allow   int
	}{
		{name: "denied before the read", allow: 0, authErr: identity.ErrDenied, reason: refused},
		{name: "undecided before the read", allow: 0, authErr: errPort, reason: undecided},
		{name: "denied at the write", allow: 1, authErr: identity.ErrDenied, reason: refused},
		{name: "undecided at the write", allow: 1, authErr: errPort, reason: undecided},
	} {
		f := newPorts(expiring("prn-alice", time.Minute))
		f.allow, f.authErr = tc.allow, tc.authErr

		_, err := f.run(t)
		if !errors.Is(err, identity.ErrDenied) || strings.Contains(err.Error(), errPort.Error()) {
			t.Errorf("%s: error = %v, want a denial with no text of the authorizer", tc.name, err)
		}

		if len(f.rows) != 0 || f.reads != tc.allow {
			t.Errorf("%s: warnings = %d, reads = %d, want 0 and %d", tc.name, len(f.rows), f.reads, tc.allow)
		}

		if len(f.entries) != 1 || f.entries[0].Outcome != audit.OutcomeDenied || f.entries[0].Subject != subject ||
			f.entries[0].Namespace != audit.ServerScope || f.entries[0].Action != tempadminwarnsvc.AuditAction ||
			!strings.HasPrefix(f.entries[0].Reason, tc.reason) {
			t.Errorf("%s: entries = %+v, want one denied entry", tc.name, f.entries)
		}
	}
}

// TestPortErrors proves that a failed port fails the run, and that the error
// holds no text of the port.
func TestPortErrors(t *testing.T) {
	t.Parallel()

	for _, fail := range []string{"list", "count", "append", "audit"} {
		f := newPorts(expiring("prn-alice", time.Minute))
		f.fail = fail

		if fail == "append" {
			f.appends = errPort
		}

		if fail == "audit" {
			f.allow = 0
		}

		if count, err := f.run(t); err == nil || count != 0 || strings.Contains(err.Error(), errPort.Error()) {
			t.Errorf("%s: run = %d, %v, want an error with no text of the port", fail, count, err)
		}
	}

	f := newPorts(expiring("prn-alice", time.Minute))
	f.appends = maintenance.ErrInMaintenance

	if _, err := f.run(t); err == nil || errors.Is(err, maintenance.ErrInMaintenance) {
		t.Errorf("maintenance: error = %v, want an error that the runner does not wait for", err)
	}
}

// TestWarningDoesNotNeedTheOutbox proves that each run writes the warning to the
// server log and to the audit log, also when the outbox fails or has the
// notification already, and that a failed audit log does not stop the others.
func TestWarningDoesNotNeedTheOutbox(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		fail          string
		appends       error
		entries, rows int
	}{
		{name: "each port works", fail: "", appends: nil, entries: 4, rows: 2},
		{name: "the outbox fails", fail: "", appends: errPort, entries: 4, rows: 0},
		{name: "the outbox is in maintenance", fail: "", appends: maintenance.ErrInMaintenance, entries: 4, rows: 0},
		{name: "the count fails", fail: "count", appends: nil, entries: 4, rows: 2},
		{name: "the audit log fails", fail: "audit", appends: nil, entries: 0, rows: 2},
	} {
		var log strings.Builder

		f := newPorts(expiring("prn-alice", 20*time.Minute), expiring("prn-bob", 20*time.Minute))
		f.fail, f.appends = tc.fail, tc.appends
		cfg := f.config()
		cfg.Logger = slog.New(slog.NewTextHandler(&log, nil))

		s, err := tempadminwarnsvc.New(cfg)
		if err != nil {
			t.Fatal(err)
		}

		for range 2 {
			if _, err := s.Run(t.Context()); (err == nil) != (tc.fail == "" && tc.appends == nil) {
				t.Errorf("%s: run error = %v", tc.name, err)
			}
		}

		text := log.String()
		if strings.Count(text, "principal=prn-") != 4 || strings.Contains(text, "canary") {
			t.Errorf("%s: log = %q, want 4 warnings and no text of a person", tc.name, text)
		}

		if len(f.entries) != tc.entries || len(f.rows) != tc.rows {
			t.Errorf("%s: entries = %d, notifications = %d, want %d and %d",
				tc.name, len(f.entries), len(f.rows), tc.entries, tc.rows)
		}

		checkEntries(t, tc.name, f.entries)
	}
}

// checkEntries fails unless each entry is the warning about one record.
func checkEntries(t *testing.T, name string, entries []audit.Entry) {
	t.Helper()

	for i := range entries {
		e := entries[i]
		if e.Outcome != audit.OutcomeSuccess || e.Action != tempadminwarnsvc.AuditAction || e.Subject != subject ||
			!strings.HasPrefix(e.Object, "temp-admin:prn-") || strings.Contains(e.Reason, "canary") {
			t.Errorf("%s: entry = %+v, want a warning about one record", name, e)
		}
	}
}
