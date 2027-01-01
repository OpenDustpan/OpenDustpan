package dustpan

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/trigger"
)

type scheduleRunners struct {
	RunnerStores

	reads int
}

func (s *scheduleRunners) Pools(ctx context.Context, ns namespace.Name) ([]runner.Pool, error) {
	s.reads++
	return s.RunnerStores.Pools(ctx, ns)
}

type scheduleServices struct {
	manager    *trigger.Manager
	dispatcher trigger.Dispatcher
}

func scheduleServer(t *testing.T, env *artifactEnv) scheduleServices {
	t.Helper()
	cfg, st, ns := env.cfg, env.store, env.ns
	cfg.triggerStore, cfg.triggerLimits = st.Triggers(), st.TriggerLimits()
	cfg.unitSettingsStore = st.UnitSettings()
	cfg.settingsConfig = settingsConfig{
		store:        st.SettingStore(),
		declarations: access.SettingDeclarations(),
		static:       nil,
	}
	grants := wireAccess(t, cfg)
	createPrincipals(t, st, ns.CreatedAt, "alice")
	change := nsChange(ns.CreatedAt, ns.Name, "grant:alice")
	in := access.GrantInput{
		Object:    identity.NamespaceObject(ns.Name),
		Role:      access.RoleAdmin,
		ExpiresAt: nil,
		Subject:   access.Subject{Kind: access.SubjectPrincipal, ID: "prn-alice"},
	}
	if _, err := grants.Grant(t.Context(), change, driftActor().Principal, in); err != nil {
		t.Fatal(err)
	}
	u := seedStack(t, st, ns, "app/prod", "stk-app")
	settings := unitRecord("", plannerLocation("", "acme/project", "main", "net"))
	settings.Unit = u
	settings.UpdatedAt = ns.CreatedAt
	_, err := st.UnitSettings().
		Put(t.Context(), settings, 0, ns.Fence(), nsChange(ns.CreatedAt, ns.Name, "settings"))
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := newJobService(env.svc, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var dispatcher trigger.Dispatcher
	manager, err := newTriggerManager(
		env.svc,
		cfg,
		&triggerPorts{records: st, entries: st, classes: st},
		jobs,
		func(c trigger.DispatcherConfig) (trigger.Dispatcher, error) {
			d, buildErr := trigger.NewDispatcher(c)
			dispatcher = d
			return d, buildErr
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return scheduleServices{manager: manager, dispatcher: dispatcher}
}

func TestScheduleAfterPoolDeletion(t *testing.T) {
	t.Parallel()
	env := artifactWiring(t)
	runners := &scheduleRunners{RunnerStores: env.cfg.runners, reads: 0}
	env.cfg.runners = runners
	server := scheduleServer(t, &env)
	checkScheduleHTTP(t, &env)
	ctx, ns := t.Context(), env.ns
	caller, err := (subjectAuthenticator{subject: "alice"}).AuthenticateToken(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	var in trigger.SaveInput
	in.Namespace, in.UnitID, in.Kind, in.Enabled, in.Frequency.Preset = ns.Name, "stk-app", trigger.KindSchedule, true, "daily"
	var info trigger.RequestInfo
	info.Channel = audit.ChannelAPI
	createJobPool(t, env.cfg.runners, ns, ns.CreatedAt)
	row, err := server.manager.Create(ctx, caller, info, in)
	if err != nil {
		t.Fatal(err)
	}
	slot, err := env.store.Triggers().NextSlot(ctx, ns.Name, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	pools, err := env.cfg.runners.Pools(ctx, ns.Name)
	if err != nil || len(pools) != 1 {
		t.Fatal("want one pool")
	}
	err = env.cfg.runners.DeletePool(ctx, pools[0].ID, ns.Fence(), nil)
	if err != nil {
		t.Fatal(err)
	}
	before := scheduleEntries(t, &env)
	reads := runners.reads
	// The access gate refuses the server credential before the planner can
	// read pools. A missing pool must never mask that denial.
	id, err := server.dispatcher.Scheduled(ctx, ns.Name, row.ID, slot)
	if id != "" || !errors.Is(err, identity.ErrDenied) || errors.Is(err, runner.ErrPoolRequired) ||
		runners.reads != reads {
		t.Fatalf("scheduled: %v", err)
	}
	checkScheduleResult(t, &env, len(before))
}

func scheduleEntries(t *testing.T, env *artifactEnv) []audit.Entry {
	t.Helper()
	page, err := env.store.List(t.Context(), env.ns.Name, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil || page.More {
		t.Fatal("cannot read all entries")
	}
	return page.Entries
}

func checkScheduleResult(t *testing.T, env *artifactEnv, before int) {
	t.Helper()
	var filter job.Filter
	filter.Namespace, filter.Limit = env.ns.Name, 10
	page, err := env.cfg.jobStore.List(t.Context(), filter)
	if err != nil || len(page.Jobs)+len(page.Damaged) != 0 {
		t.Fatal("expected an empty job list")
	}
	entries := scheduleEntries(t, env)
	// A gate denial is not a pool refusal. The gate can have its own entry.
	if len(entries) > before+1 {
		t.Fatal("duplicate denial")
	}
	if len(entries) > before &&
		(entries[0].Outcome != audit.OutcomeDenied || entries[0].Reason == "runner.pool-required") {
		t.Fatal("wrong denial")
	}
}

func checkScheduleHTTP(t *testing.T, env *artifactEnv) {
	t.Helper()
	env.cfg.authenticator = subjectAuthenticator{subject: "alice"}
	env.cfg.watch = newWorkerWatch(env.cfg)
	h, err := newTriggersHandler(env.svc, env.cfg, func() { t.Error("audit failed") })
	if err != nil || h == nil {
		t.Fatalf("handler: %v", err)
	}
	before := len(scheduleEntries(t, env))
	req := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/api/dustpan/v1/namespaces/acme/units/stk-app/triggers",
		strings.NewReader(`{"kind":"schedule","frequency":{"preset":"daily"}}`),
	)
	req.Header.Set("Authorization", "token "+artifactRouteToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || rec.Header().Get("Location") != "" {
		t.Fatalf("schedule POST: %d", rec.Code)
	}
	for _, part := range []string{`"errorCode":"runner.pool-required"`, `"feature":"schedule-triggers"`, `"purpose":"jobs"`} {
		if !strings.Contains(rec.Body.String(), part) {
			t.Fatal("wrong schedule refusal")
		}
	}
	entries := scheduleEntries(t, env)
	if len(entries) != before+1 || entries[0].Outcome != audit.OutcomeDenied || entries[0].ObjectID != "stk-app" {
		t.Fatal("wrong save audit")
	}
}
