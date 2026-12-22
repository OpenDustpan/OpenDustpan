package dustpan

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/internal/tempadminwarnsvc"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// TestLastAdministratorWarning proves, with the built-in store and the
// built-in authorizer, that the server warns one time before the last site
// administrator expires, that the schedule runs the job, and that the expiry
// still ends the administrator.
func TestLastAdministratorWarning(t *testing.T) {
	t.Parallel()

	st := openScheduleChainStore(t)
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	at := start
	cfg := defaultSettings()
	cfg.now = func() time.Time { return at }
	cfg.namespaceStore, cfg.durableStore, cfg.sinks.store = st, st.DurableOperations(), st.NotificationSinks()
	cfg.logger = slog.New(slog.DiscardHandler)

	authz, err := defaultAuthorizer(cfg)
	if err != nil {
		t.Fatal(err)
	}

	cfg.authorizer = authz

	var workers assembleWorkersOut
	if err = workers.configureLastAdminWarnings(cfg); err != nil || workers.adminWarnings == nil {
		t.Fatalf("the server has no warning job: %v", err)
	}

	s := testServer(cfg.durableStore, "one")
	s.lastAdminWarnings = workers.adminWarnings
	run := lastAdminWarningStep(t, s)

	records := seedLastAdministrator(t, cfg, st)

	for _, tc := range []struct {
		elapsed time.Duration
		want    int
	}{{0, 0}, {29 * time.Minute, 0}, {30 * time.Minute, 1}, {35 * time.Minute, 1}, {time.Hour, 1}} {
		at = start.Add(tc.elapsed)

		var step durable.StepContext
		if _, err := run(t.Context(), step); err != nil {
			t.Fatalf("run after %s: %v", tc.elapsed, err)
		}

		rows, err := st.Notifications().After(t.Context(), notify.ServerScope(), 0, 10)
		if err != nil || len(rows) != tc.want {
			t.Fatalf("warnings after %s = %d, %v, want %d", tc.elapsed, len(rows), err, tc.want)
		}
	}

	sweep := tempAdminSweepOf(cfg, records)
	if sweep == nil {
		t.Fatal("no expiry of temporary administrators")
	}

	if done, err := sweep.run(t.Context()); err != nil || len(done) != 1 {
		t.Fatalf("expiry = %v, %v, want one record", done, err)
	}
}

// lastAdminWarningStep returns the step of the warning job of s. It fails
// unless s has one schedule and one runner kind for the job.
func lastAdminWarningStep(t *testing.T, s *Server) durable.StepFunc {
	t.Helper()

	schedules := 0

	for _, spec := range s.jobSchedules() {
		if spec.Kind == kindLastAdminWarning && spec.Interval == lastAdminWarningInterval {
			schedules++
		}
	}

	var steps []durable.Step

	for _, kind := range s.jobKinds() {
		if kind.Kind == kindLastAdminWarning {
			steps = append(steps, kind.Steps...)
		}
	}

	if schedules != 1 || len(steps) != 1 {
		t.Fatalf("schedules = %d, steps = %d, want one of each", schedules, len(steps))
	}

	return steps[0].Run
}

// TestLastAdministratorWarningNeedsAuthorizer proves that a server with no
// authorizer runs no warning job.
func TestLastAdministratorWarningNeedsAuthorizer(t *testing.T) {
	t.Parallel()

	st := openScheduleChainStore(t)
	cfg := defaultSettings()
	cfg.namespaceStore, cfg.durableStore, cfg.sinks.store = st, st.DurableOperations(), st.NotificationSinks()
	cfg.logger, cfg.authorizer = slog.New(slog.DiscardHandler), nil

	var workers assembleWorkersOut
	if err := workers.configureLastAdminWarnings(cfg); err != nil || workers.adminWarnings != nil {
		t.Fatalf("warning job = %v, %v, want none", workers.adminWarnings, err)
	}
}

// seedLastAdministrator makes prn-alice a temporary administrator of one hour
// and the only site administrator of st, at the time of cfg.
func seedLastAdministrator(t *testing.T, cfg *settings, st *sqlite.Store) *tempadmin.Service {
	t.Helper()

	at := cfg.now()

	savePrincipal(t, st, "prn-alice", "alice")

	records, err := newTempAdminService(cfg)
	if err != nil || records == nil {
		t.Fatalf("temporary administrator service = %v, %v", records, err)
	}

	in := tempadmin.Input{Subject: "alice", PrincipalID: "prn-alice", CreatedBy: "host", Reason: "lost access"}
	entry := storetest.ServerChange(at, tempadmin.Ref("prn-alice"))

	_, err = records.CreateWithLifetime(t.Context(), entry, in, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-alice",
		Role: access.RoleSiteAdministrator, CreatedBy: tempadmin.HostSubject,
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: "prn-alice"},
	}

	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}
	entry = storetest.ServerChange(at, access.GrantRef(grant))
	if err := st.CreateGrant(t.Context(), grant, fence, entry, nil); err != nil {
		t.Fatal(err)
	}

	return records
}

// TestLastAdministratorWarningDenialGetsNoRetry proves that a server whose
// housekeeping principal lost its grant writes one denied entry for one run of
// the schedule: the runner does not try the denied step again.
func TestLastAdministratorWarningDenialGetsNoRetry(t *testing.T) {
	t.Parallel()

	st := openScheduleChainStore(t)
	cfg := defaultSettings()
	cfg.namespaceStore, cfg.durableStore, cfg.sinks.store = st, st.DurableOperations(), st.NotificationSinks()
	cfg.logger, cfg.authorizer = slog.New(slog.DiscardHandler), denyAllAuthorizer{}

	var workers assembleWorkersOut
	if err := workers.configureLastAdminWarnings(cfg); err != nil {
		t.Fatal(err)
	}

	s := testServer(cfg.durableStore, "one")
	s.lastAdminWarnings = workers.adminWarnings

	var step durable.StepContext

	_, err := lastAdminWarningStep(t, s)(t.Context(), step)
	if !errors.Is(err, identity.ErrDenied) || !isPermanent(err) {
		t.Fatalf("denied run = %v, want a denial with no retry", err)
	}
}

// isPermanent reports whether err is an error of durable.Permanent.
func isPermanent(err error) bool {
	want := reflect.TypeOf(durable.Permanent(identity.ErrDenied))

	for ; err != nil; err = errors.Unwrap(err) {
		if reflect.TypeOf(err) == want {
			return true
		}
	}

	return false
}

// denyAllAuthorizer refuses each action.
type denyAllAuthorizer struct{}

func (denyAllAuthorizer) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	return identity.ErrDenied
}

func (denyAllAuthorizer) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	var none identity.Scope

	return none, identity.ErrDenied
}

// TestLastAdministratorWarningInMaintenance runs the job in maintenance mode,
// when the outbox refuses the notification. The error of the step gets no
// retry and is not the one that makes the runner wait and run the step again,
// so one tick of the schedule writes one audit entry.
func TestLastAdministratorWarningInMaintenance(t *testing.T) {
	t.Parallel()

	st := openScheduleChainStore(t)
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	at := start
	cfg := defaultSettings()
	cfg.now = func() time.Time { return at }
	cfg.namespaceStore, cfg.durableStore, cfg.sinks.store = st, st.DurableOperations(), st.NotificationSinks()
	cfg.logger = slog.New(slog.DiscardHandler)

	authz, err := defaultAuthorizer(cfg)
	if err != nil {
		t.Fatal(err)
	}

	cfg.authorizer = authz

	var workers assembleWorkersOut
	if err = workers.configureLastAdminWarnings(cfg); err != nil {
		t.Fatal(err)
	}

	s := testServer(cfg.durableStore, "one")
	s.lastAdminWarnings = workers.adminWarnings

	seedLastAdministrator(t, cfg, st)

	if err = st.SetState(t.Context(), maintenance.StateMaintenance); err != nil {
		t.Fatal(err)
	}

	at = start.Add(40 * time.Minute)

	var step durable.StepContext

	_, err = lastAdminWarningStep(t, s)(t.Context(), step)
	if err == nil || errors.Is(err, maintenance.ErrInMaintenance) || !isPermanent(err) {
		t.Fatalf("run in maintenance = %v, want an error with no retry", err)
	}

	listing, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: 1, Before: 0})
	if err != nil || len(listing.Entries) != 1 || listing.Entries[0].Action != tempadminwarnsvc.AuditAction {
		t.Fatalf("newest entry = %+v, %v, want the warning", listing.Entries, err)
	}
}

// TestLastAdministratorWarningNeedsItsStores proves that a server without the
// stores of the job says in its log that it records no warning.
func TestLastAdministratorWarningNeedsItsStores(t *testing.T) {
	t.Parallel()

	st := openScheduleChainStore(t)

	for name, change := range map[string]func(cfg *settings){
		"no durable store": func(cfg *settings) { cfg.durableStore = nil },
		"no outbox":        func(cfg *settings) { cfg.sinks.store = nil },
		"no records":       func(cfg *settings) { cfg.namespaceStore = nil },
	} {
		var log strings.Builder

		cfg := defaultSettings()
		cfg.namespaceStore, cfg.durableStore, cfg.sinks.store = st, st.DurableOperations(), st.NotificationSinks()
		cfg.logger = slog.New(slog.NewTextHandler(&log, nil))
		change(cfg)

		var workers assembleWorkersOut
		if err := workers.configureLastAdminWarnings(cfg); err != nil || workers.adminWarnings != nil {
			t.Errorf("%s: warning job = %v, %v, want none", name, workers.adminWarnings, err)
		}

		if !strings.Contains(log.String(), "records no warning about the last site administrator") {
			t.Errorf("%s: log = %q, want a line about the missing warning", name, log.String())
		}
	}
}
