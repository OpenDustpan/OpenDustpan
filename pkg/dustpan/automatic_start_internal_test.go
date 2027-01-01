package dustpan

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/trigger"
)

// countedStarts is the job service behind the real job starter of triggers.
type countedStarts struct {
	job.Starter

	starts int
}

func (s *countedStarts) Start(context.Context, job.Actor, job.StartRequest) (job.Job, error) {
	s.starts++

	var j job.Job
	j.ID = "job-1"

	return j, nil
}

// lateRecords calls change after the first read of a principal.
type lateRecords struct {
	principal.RecordStore

	change func()
	reads  int
}

func (r *lateRecords) GetPrincipal(ctx context.Context, id string) (principal.Principal, error) {
	p, err := r.RecordStore.GetPrincipal(ctx, id)
	r.reads++
	if r.reads == 1 && r.change != nil {
		r.change()
	}

	return p, err
}

// TestAutomaticStartStaysClosed sends an upstream event through the trigger
// services of the server, with the SQL store, the default authorizer and the
// job starter. No case starts a job, also when the service holds every grant.
func TestAutomaticStartStaysClosed(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		change func(s *automaticStart, t *testing.T)
		// versions is the number of reads of the final version. Only a start
		// that passes each check of the service reads it again.
		versions int
	}{
		{"service with grants", (*automaticStart).grant, 2},
		{"service without grants", nil, 1},
		{"service disabled during the check", (*automaticStart).disableLate, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			s := newAutomaticStart(t)
			if tc.change != nil {
				tc.change(s, t)
			}

			out, err := s.dispatch(t)
			if err != nil || len(out) != 1 || out[0].Job != "" || !errors.Is(out[0].Err, trigger.ErrRunAs) {
				t.Fatalf("Upstream = %+v, %v, want one refused start", out, err)
			}
			if s.jobs.starts != 0 {
				t.Errorf("%d jobs started, want 0", s.jobs.starts)
			}
			if s.finals.reads != tc.versions {
				t.Errorf("%d reads of the final version, want %d", s.finals.reads, tc.versions)
			}

			wantAutomaticRefusal(t, &s.env)
		})
	}
}

// countedFinals is a job.Store with one final version.
type countedFinals struct {
	job.Store

	err   error
	reads int
}

func (s *countedFinals) FinalVersion(context.Context, namespace.Name, string) (job.FinalVersion, bool, error) {
	s.reads++

	return job.FinalVersion{UnitID: "stk-src", VersionID: "v-2", Commit: "", Job: "", At: time.Time{}}, true, s.err
}

func wantAutomaticRefusal(t *testing.T, env *artifactEnv) {
	t.Helper()

	refused := 0

	entries := scheduleEntries(t, env)
	for i := range entries {
		e := &entries[i]
		if e.Action != string(trigger.StartAction) {
			continue
		}

		refused++

		if e.Outcome != audit.OutcomeDenied || e.Subject != principal.NamespaceSubjectPrefix+"prn-ci" ||
			e.ObjectID != "stk-app" ||
			e.Reason != "trigger.run-as-denied" {
			t.Errorf("wrong entry of the refusal: %+v", *e)
		}
	}

	if refused != 1 {
		t.Errorf("%d entries of the refusal, want 1", refused)
	}
}

// automaticStart holds the trigger services of a server with one follows
// trigger of acme, from src/prod to app/prod, and its service principal.
type automaticStart struct {
	grants  *access.Service
	jobs    *countedStarts
	finals  *countedFinals
	records *lateRecords
	env     artifactEnv
	service principal.Principal
	source  graph.Unit
}

func newAutomaticStart(t *testing.T) *automaticStart {
	t.Helper()

	env := artifactWiring(t)
	cfg, st, ns := env.cfg, env.store, env.ns
	cfg.settingsConfig = settingsConfig{
		store: st.SettingStore(), declarations: access.SettingDeclarations(), static: nil,
	}
	grants := wireAccess(t, cfg)
	target := seedStack(t, st, ns, "app/prod", "stk-app")
	source := seedStack(t, st, ns, "src/prod", "stk-src")

	service := principaltest.AsNamespaceService(principal.Principal{
		CreatedAt: ns.CreatedAt, UpdatedAt: ns.CreatedAt, DisabledAt: time.Time{}, ID: "prn-ci", Subject: "ci-plan",
		DisplayName: "Plan service", Kind: principal.KindService, Source: principal.SourceLocal,
		Namespace: ns.Name, GroupCount: 0, BreakGlass: false,
	})
	entry := nsChange(ns.CreatedAt, ns.Name, principal.Ref(service.ID))
	if err := st.CreateNamespacePrincipal(t.Context(), service, ns.Fence(), entry); err != nil {
		t.Fatalf("create the service: %v", err)
	}

	s := &automaticStart{
		grants: grants, jobs: &countedStarts{Starter: nil, starts: 0},
		finals:  &countedFinals{Store: nil, err: nil, reads: 0},
		records: &lateRecords{RecordStore: st, change: nil, reads: 0},
		env:     env, service: service,
		source: graph.Unit{Namespace: ns.Name, Tool: source.Tool(), ID: source.UnitID()},
	}
	cfg.jobStore = s.finals
	cfg.triggerLimits = st.TriggerLimits()
	cfg.triggerStore = wiredFollower{Store: nil, row: trigger.Trigger{
		ID: "f1", Kind: trigger.KindFollows, Source: s.source, Enabled: true,
		Unit:      graph.Unit{Namespace: ns.Name, Tool: target.Tool(), ID: target.UnitID()},
		Frequency: trigger.Frequency{Preset: "", Cron: ""},
		LastSaver: "alice", LastSaverID: "prn-alice", RunAsID: service.ID, Paths: trigger.StoredPaths(""),
	}}

	return s
}

// grant gives the service each action of an automatic start.
func (s *automaticStart) grant(t *testing.T) {
	t.Helper()

	ns := s.env.ns
	in := access.GrantInput{
		Object: identity.NamespaceObject(ns.Name), Role: access.RolePlanner, ExpiresAt: nil,
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: s.service.ID},
	}

	change := nsChange(ns.CreatedAt, ns.Name, "grant:ci-plan")
	if _, err := s.grants.Grant(t.Context(), change, driftActor().Principal, in); err != nil {
		t.Fatalf("grant: %v", err)
	}
}

// disableLate disables the service after the dispatcher read its record. Its
// grants stay.
func (s *automaticStart) disableLate(t *testing.T) {
	t.Helper()
	s.grant(t)

	s.records.change = func() {
		entry := storetest.ServerChange(s.env.ns.CreatedAt.Add(time.Hour), principal.Ref(s.service.ID))
		if err := s.env.store.DisablePrincipal(t.Context(), s.service.ID, entry); err != nil {
			t.Errorf("disable the service: %v", err)
		}
	}
}

// dispatch sends one final version to the dispatcher that newTriggerManager
// builds.
func (s *automaticStart) dispatch(t *testing.T) ([]trigger.Outcome, error) {
	t.Helper()

	var dispatcher trigger.Dispatcher

	_, err := newTriggerManager(s.env.svc, s.env.cfg, &triggerPorts{
		records: s.records, entries: s.env.store, classes: s.env.store,
	}, s.jobs,
		func(c trigger.DispatcherConfig) (trigger.Dispatcher, error) {
			d, buildErr := trigger.NewDispatcher(c)
			dispatcher = d

			return d, buildErr
		})
	if err != nil {
		t.Fatalf("newTriggerManager: %v", err)
	}

	if dispatcher == nil {
		t.Fatal("newTriggerManager built no dispatcher")
	}

	return dispatcher.Upstream(t.Context(), trigger.Applied{Unit: s.source, Version: "v-2"})
}
