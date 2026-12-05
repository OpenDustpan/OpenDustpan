package removalalertsvc_test

import (
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/removalalertsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/principal"
)

func TestNewDisableNoticeRefusesMissingPort(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		edit func(*removalalertsvc.DisableNoticeConfig)
	}{
		{"the outbox", func(c *removalalertsvc.DisableNoticeConfig) { c.Outbox = nil }},
		{"the audit log", func(c *removalalertsvc.DisableNoticeConfig) { c.Audit = nil }},
		{"the logger", func(c *removalalertsvc.DisableNoticeConfig) { c.Logger = nil }},
		{"the clock", func(c *removalalertsvc.DisableNoticeConfig) { c.Now = nil }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newDisableNoticeFixture()
			cfg := removalalertsvc.DisableNoticeConfig{
				Outbox: f.outbox, Audit: f.audit, Logger: slog.New(f.logs), Now: func() time.Time { return f.clock },
			}
			tc.edit(&cfg)

			if _, err := removalalertsvc.NewDisableNotice(cfg); !errors.Is(err, removalalertsvc.ErrMissingDependency) {
				t.Fatalf("NewDisableNotice() = %v, want ErrMissingDependency", err)
			}
		})
	}
}

func TestNotifyRefusesEmptyActor(t *testing.T) {
	t.Parallel()

	f := newDisableNoticeFixture()
	svc := f.service(t)

	err := svc.Notify(t.Context(), "prn-bg1", "", "actor-1", 1)
	if !errors.Is(err, removalalertsvc.ErrInvalidInput) {
		t.Fatalf("Notify() = %v, want ErrInvalidInput", err)
	}

	if len(f.outbox.stored()) != 0 {
		t.Fatalf("notifications after empty actor = %d, want 0", len(f.outbox.stored()))
	}
	if len(f.audit.stored()) != 0 {
		t.Fatalf("audit entries after empty actor = %d, want 0", len(f.audit.stored()))
	}
}

func TestNotifyRefusesEmptyAccount(t *testing.T) {
	t.Parallel()

	f := newDisableNoticeFixture()
	svc := f.service(t)

	err := svc.Notify(t.Context(), "", "actor-kind", "actor-1", 1)
	if !errors.Is(err, removalalertsvc.ErrInvalidInput) {
		t.Fatalf("Notify() = %v, want ErrInvalidInput", err)
	}

	if len(f.outbox.stored()) != 0 {
		t.Fatalf("notifications after empty account = %d, want 0", len(f.outbox.stored()))
	}
	if len(f.audit.stored()) != 0 {
		t.Fatalf("audit entries after empty account = %d, want 0", len(f.audit.stored()))
	}
}

func TestNotifyWritesNoticeAndAuditEntry(t *testing.T) {
	t.Parallel()

	f := newDisableNoticeFixture()
	svc := f.service(t)

	accountID := "prn-bg1"
	actorKind := "person"
	actorID := "prn-admin1"
	remaining := int64(1)

	err := svc.Notify(t.Context(), accountID, actorKind, actorID, remaining)
	if err != nil {
		t.Fatalf("Notify() = %v, want nil", err)
	}

	notes := f.outbox.stored()
	if len(notes) != 1 {
		t.Fatalf("notifications = %d, want 1", len(notes))
	}

	want := wantNotice{accountID: accountID, actorKind: actorKind, actorID: actorID, clock: f.clock}
	checkDisableNotice(t, notes[0], want)

	entries := f.audit.stored()
	if len(entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(entries))
	}

	checkDisableNoticeEntry(t, entries[0], want)

	warnings := f.logs.warnings("break-glass disable notice")
	if len(warnings) != 1 {
		t.Fatalf("WARN lines = %d, want 1", len(warnings))
	}
}

// wantNotice holds the expected fields of one disable notice.
type wantNotice struct {
	accountID string
	actorKind string
	actorID   string
	clock     time.Time
}

// checkDisableNotice checks the type, scope, severity, recipients,
// attributes and summary of one notice.
func checkDisableNotice(t *testing.T, n notify.Notification, want wantNotice) {
	t.Helper()

	if n.Type != notify.BreakGlassDisabled {
		t.Fatalf("notice type = %q, want %q", n.Type, notify.BreakGlassDisabled)
	}

	if !n.Scope.SameID(notify.ServerScope()) {
		t.Fatalf("notice scope = %v, want server scope", n.Scope)
	}

	if n.Severity != notify.SeverityWarning {
		t.Fatalf("notice severity = %q, want warning", n.Severity)
	}

	if len(n.Recipients) != 1 || !n.Recipients[0].Admins {
		t.Fatalf("notice recipients = %+v, want admins", n.Recipients)
	}

	expectedAttrs := map[string]string{
		"principal.id":      want.accountID,
		"actor.kind":        want.actorKind,
		"actor.id":          want.actorID,
		"enabled.remaining": "1",
	}
	for key, value := range expectedAttrs {
		if n.Attributes[key] != value {
			t.Fatalf("notice attribute %s = %q, want %q", key, n.Attributes[key], value)
		}
	}

	if !strings.Contains(n.Summary, want.accountID) || !strings.Contains(n.Summary, want.actorID) {
		t.Fatalf("summary = %q, want it to hold the account and actor", n.Summary)
	}
}

// checkDisableNoticeEntry checks the audit entry of one stored notice.
func checkDisableNoticeEntry(t *testing.T, e audit.Entry, want wantNotice) {
	t.Helper()

	if e.Action != principal.AuditActionBreakGlassDisableNotice {
		t.Fatalf("audit action = %q, want %q", e.Action, principal.AuditActionBreakGlassDisableNotice)
	}

	if e.Namespace != audit.ServerScope {
		t.Fatalf("audit namespace = %q, want %q", e.Namespace, audit.ServerScope)
	}

	if e.Kind != audit.KindChange {
		t.Fatalf("audit kind = %q, want change", e.Kind)
	}

	if e.Outcome != audit.OutcomeSuccess {
		t.Fatalf("audit outcome = %q, want success", e.Outcome)
	}

	if e.Object != principal.Ref(want.accountID) {
		t.Fatalf("audit object = %q, want %q", e.Object, principal.Ref(want.accountID))
	}

	checkDisableNoticeChanges(t, e.Changes, want)
}

// checkDisableNoticeChanges checks the audit changes of one stored notice.
func checkDisableNoticeChanges(t *testing.T, changes []audit.Change, want wantNotice) {
	t.Helper()

	expected := map[string]string{
		"principal.id":      want.accountID,
		"actor.kind":        want.actorKind,
		"actor.id":          want.actorID,
		"enabled.remaining": "1",
		"disabled.at":       want.clock.UTC().Format(time.RFC3339Nano),
	}

	if len(changes) != len(expected) {
		t.Fatalf("audit changes count = %d, want %d", len(changes), len(expected))
	}

	for _, change := range changes {
		wantValue := expected[change.Key]
		if wantValue == "" {
			t.Fatalf("unexpected audit change key %q", change.Key)
		}

		if change.New != wantValue {
			t.Fatalf("audit change %s = %q, want %q", change.Key, change.New, wantValue)
		}
	}
}

func TestNotifyOutboxFailureWritesAuditFailure(t *testing.T) {
	t.Parallel()

	f := newDisableNoticeFixture()
	f.outbox.err = errOutbox
	svc := f.service(t)

	err := svc.Notify(t.Context(), "prn-bg1", "person", "prn-admin1", 1)
	if !errors.Is(err, errOutbox) {
		t.Fatalf("Notify() = %v, want outbox error", err)
	}

	if len(f.outbox.stored()) != 0 {
		t.Fatalf("notifications after outbox error = %d, want 0", len(f.outbox.stored()))
	}

	entries := f.audit.stored()
	if len(entries) != 1 {
		t.Fatalf("audit entries after outbox error = %d, want 1 (failure entry)", len(entries))
	}

	e := entries[0]
	if e.Action != principal.AuditActionBreakGlassDisableNotice {
		t.Fatalf("audit action = %q, want %q", e.Action, principal.AuditActionBreakGlassDisableNotice)
	}
	if e.Outcome != audit.OutcomeFailure {
		t.Fatalf("audit outcome = %q, want failure", e.Outcome)
	}
	if e.Reason != "" {
		t.Fatalf("audit reason = %q, want empty", e.Reason)
	}
}

func TestNotifyAuditFailureReturnsError(t *testing.T) {
	t.Parallel()

	f := newDisableNoticeFixture()
	f.audit.err = errAudit
	svc := f.service(t)

	err := svc.Notify(t.Context(), "prn-bg1", "person", "prn-admin1", 1)
	if !errors.Is(err, errAudit) {
		t.Fatalf("Notify() = %v, want audit error", err)
	}

	if len(f.outbox.stored()) != 1 {
		t.Fatalf("notifications after audit error = %d, want 1 (outbox succeeded)", len(f.outbox.stored()))
	}
	if len(f.audit.stored()) != 0 {
		t.Fatalf("audit entries after audit error = %d, want 0", len(f.audit.stored()))
	}
}

type disableNoticeFixture struct {
	outbox *fakeOutbox
	audit  *fakeAudit
	logs   *capturedLog
	clock  time.Time
}

func newDisableNoticeFixture() *disableNoticeFixture {
	return &disableNoticeFixture{
		outbox: &fakeOutbox{mu: sync.Mutex{}, appended: nil, err: nil},
		audit:  &fakeAudit{mu: sync.Mutex{}, entries: nil, err: nil},
		logs:   &capturedLog{mu: sync.Mutex{}, records: nil},
		clock:  testAt(),
	}
}

func (f *disableNoticeFixture) service(t *testing.T) *removalalertsvc.DisableNotice {
	t.Helper()

	svc, err := removalalertsvc.NewDisableNotice(removalalertsvc.DisableNoticeConfig{
		Outbox: f.outbox, Audit: f.audit, Logger: slog.New(f.logs), Now: func() time.Time { return f.clock },
	})
	if err != nil {
		t.Fatalf("NewDisableNotice() = %v", err)
	}

	return svc
}
