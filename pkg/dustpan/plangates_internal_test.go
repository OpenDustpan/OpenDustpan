package dustpan

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// evaluatorFunc is a planEvaluator from a function.
type evaluatorFunc func(gate.Change) (gate.Decision, error)

func (f evaluatorFunc) Evaluate(_ context.Context, c gate.Change) (gate.Decision, error) { return f(c) }

// fakeStarters holds principals by ID, and their groups. It finds a principal by
// its subject too, as the principal store does.
type fakeStarters map[string]principal.Principal

func (f fakeStarters) GetPrincipal(_ context.Context, id string) (principal.Principal, error) {
	p, ok := f[id]
	if !ok {
		return p, principal.ErrNotFound
	}

	return p, nil
}

func (f fakeStarters) GetPrincipalBySubject(_ context.Context, subject string) (principal.Principal, error) {
	for id := range f {
		if f[id].Subject == subject {
			return f[id], nil
		}
	}

	var none principal.Principal

	return none, principal.ErrNotFound
}

func (fakeStarters) ListActiveGroupIDsOf(context.Context, string) ([]string, error) {
	return []string{"grp-1"}, nil
}

func planTestFence() namespace.Fence { return namespace.Fence{Namespace: "acme", FailoverVersion: 1} }

// plannedJob returns a queued job whose plan waits for the gates.
func plannedJob(t *testing.T) job.Job {
	t.Helper()

	var plan job.PlanRef

	plan.ID, plan.StateVersion = "pln-1", "stv-1"

	j := testPlanJob("job-1", 1)
	j.State, j.Source = job.StateQueued, job.SourceAPI
	j.StartedBy, j.StartedByID, j.StartedWith = "ada", "prn-ada", identity.CredentialSession
	j.Spec.Unit = jobTestUnit(t, "acme", "web").WithUnitID("unt-abc")
	j.Spec.Operation = job.OperationApply
	j.Spec.Location.Ref, j.Spec.Location.Revision, j.Spec.RefProtected = "main", "c0ffee", true
	j.Phases[0].Plan = &plan

	return j
}

func planGatesOf(evaluate evaluatorFunc) planGates {
	var ada, bot, svc principal.Principal

	ada.ID, ada.Subject, ada.Kind = "prn-ada", "ada", principal.KindPerson
	bot.ID, bot.Subject, bot.Kind = "prn-bot", "bot", principal.KindWorkload
	svc.ID, svc.Subject, svc.Kind = "prn-svc", "svc", principal.KindService
	starters := fakeStarters{"prn-ada": ada, "prn-bot": bot, "prn-svc": svc}

	return planGates{gates: evaluate, starters: starters, subjects: principalSubjects{principals: starters}}
}

// TestPlanGatesResult proves that a decision with a record is a decision of the
// plan, that only a deny of a gate is a deny, and that an answer with no record
// decides nothing.
func TestPlanGatesResult(t *testing.T) {
	t.Parallel()

	refused := func(err error, record gate.RecordID) error {
		return &gate.RefusalError{Err: err, Record: record, Messages: nil, Job: nil}
	}

	for name, tc := range map[string]struct {
		result gate.Result
		err    error
		want   gate.Result
	}{
		"allow":             {gate.ResultAllow, nil, gate.ResultAllow},
		"warn":              {gate.ResultWarn, nil, gate.ResultWarn},
		"open approvals":    {gate.ResultAwaitingApproval, nil, gate.ResultAwaitingApproval},
		"deny":              {"", refused(gate.ErrDenied, "gdr-1"), gate.ResultDeny},
		"gate in error":     {"", refused(gate.ErrRuleFailed, "gdr-1"), gate.ResultError},
		"engine down":       {"", refused(gate.ErrUnavailable, "gdr-1"), gate.ResultError},
		"refusal no record": {"", refused(gate.ErrDenied, ""), ""},
		"store down":        {"", errJobStoreDown, ""},
		"denied no refusal": {"", identity.ErrDenied, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := plannedJob(t)
			g := planGatesOf(func(gate.Change) (gate.Decision, error) {
				var d gate.Decision

				if tc.err == nil {
					d.Record, d.Result = "gdr-1", tc.result
				}

				return d, tc.err
			})

			var want job.PlanDecision

			if tc.want != "" {
				want.Record, want.Result, want.Plan = "gdr-1", tc.want, j.Phases[0].Plan.Binding()
			}

			d, err := g.decide(t.Context(), &j, planTestFence())
			if d != want || (err == nil) != (tc.want != "") {
				t.Fatalf("decide = %+v, %v; want %+v", d, err, want)
			}
		})
	}
}

// TestPlanGatesChange proves that the change has the facts of the job record.
func TestPlanGatesChange(t *testing.T) {
	t.Parallel()

	j := plannedJob(t)
	fence := planTestFence()

	c, err := planGatesOf(nil).change(t.Context(), &j, fence)
	if err != nil {
		t.Fatalf("change: %v", err)
	}

	var wantChange gate.Change

	wantChange.Point, wantChange.Namespace, wantChange.Fence = gate.PointChangePlanned, "acme", fence
	wantChange.Ref = gate.ChangeRef{Kind: gate.ChangeJob, ID: "job-1"}
	wantChange.Author, wantChange.Operation = "ada", gate.OperationApply
	wantChange.Units = []identity.Object{j.Spec.Unit}
	wantChange.Source, wantChange.Subject = c.Source, c.Subject

	if !reflect.DeepEqual(c, wantChange) {
		t.Fatalf("change = %+v, want %+v", c, wantChange)
	}

	want := gate.SourceFacts{
		Kind: gate.SourceAPI, Ref: "main", Protected: true, Commit: "c0ffee", UpstreamUnit: "",
	}
	if c.Source != want {
		t.Fatalf("source = %+v, want %+v", c.Source, want)
	}

	var wantSubject gate.Subject

	wantSubject.ID, wantSubject.PrincipalID, wantSubject.GroupIDs = "ada", "prn-ada", []string{"grp-1"}
	wantSubject.Kind, wantSubject.Credential = gate.PrincipalPerson, gate.CredentialSession

	if !reflect.DeepEqual(c.Subject, wantSubject) {
		t.Fatalf("subject = %+v, want %+v", c.Subject, wantSubject)
	}

	j.StartedBy, j.StartedByID, j.StartedWith = "bot", "prn-bot", identity.CredentialTrustToken

	c, err = planGatesOf(nil).change(t.Context(), &j, fence)
	if err != nil || c.Subject.Kind != gate.PrincipalService || c.Subject.Credential != gate.CredentialTrustToken {
		t.Fatalf("subject of a workload = %+v, %v", c.Subject, err)
	}

	j.StartedBy, j.StartedByID, j.StartedWith = "svc", "prn-svc", identity.CredentialServer

	c, err = planGatesOf(nil).change(t.Context(), &j, fence)
	if err != nil || c.Subject.Kind != gate.PrincipalService || c.Subject.Credential != gate.CredentialServer {
		t.Fatalf("subject of a service with the server credential = %+v, %v", c.Subject, err)
	}
}

// TestPlanGatesRefuseHostileJobs sends job records that must not reach the
// gates. The evaluator allows each change, so only the checks of the adapter
// refuse.
func TestPlanGatesRefuseHostileJobs(t *testing.T) {
	t.Parallel()

	for name, edit := range map[string]func(*job.Job){
		"no credential":            func(j *job.Job) { j.StartedWith = "" },
		"unknown credential":       func(j *job.Job) { j.StartedWith = "root" },
		"credential of the server": func(j *job.Job) { j.StartedWith = identity.CredentialServer },
		"deleted starter":          func(j *job.Job) { j.StartedByID = "prn-gone" },
		"same subject, other ID":   func(j *job.Job) { j.StartedByID = "" },
		"unknown source":           func(j *job.Job) { j.Source = "root" },
		"apply with no plan phase": func(j *job.Job) { j.Phases[0].Kind = job.PhaseApply },
		"operation with no apply":  func(j *job.Job) { j.Spec.Operation = job.OperationPlan },
		"unknown operation":        func(j *job.Job) { j.Spec.Operation = "wipe" },
		"no stored plan":           func(j *job.Job) { j.Phases[0].Plan = nil },
		"plan phase":               func(j *job.Job) { j.Current = 0 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := plannedJob(t)
			edit(&j)

			asked := false
			g := planGatesOf(func(gate.Change) (gate.Decision, error) {
				asked = true

				var d gate.Decision

				d.Record, d.Result = "gdr-1", gate.ResultAllow

				return d, nil
			})

			if d, err := g.decide(t.Context(), &j, planTestFence()); err == nil || asked || d.Record != "" {
				t.Fatalf("decide = %+v, %v, asked %v; want a refusal before the gates", d, err, asked)
			}
		})
	}
}

// queuedPlanForGates creates a stored plan and wires the real gate service.
func queuedPlanForGates(t *testing.T, env *artifactEnv) job.Job {
	t.Helper()

	var plan job.PlanRef

	plan.ID, plan.CreatedAt = "pln-1", env.ns.CreatedAt
	made := queuedApplyWith(t, env, func(j *job.Job) { j.Phases[0].Plan = &plan })
	wireGateService(t, env)

	return made
}

// TestPlanGatesWithoutInputKeys checks that an unknown set of keys does not
// block an unrelated plan. The decision must still record that the keys are unknown.
func TestPlanGatesWithoutInputKeys(t *testing.T) {
	t.Parallel()

	env := artifactWiring(t)
	j := queuedPlanForGates(t, &env)
	decide := newPlanDecider(env.svc, env.cfg)
	if decide == nil {
		t.Fatal("no plan decider")
	}

	d, err := decide(t.Context(), &j, env.ns.Fence())
	if err != nil || d.Result != gate.ResultAllow {
		t.Fatalf("plan decision = %+v, %v, want allow", d, err)
	}

	rec, err := env.store.Records().Get(t.Context(), env.ns.Name, d.Record)
	if err != nil || rec.Change.ID != string(j.ID) || len(rec.Units) != 1 {
		t.Fatalf("record = %+v, %v, want the decision for the job", rec, err)
	}

	facts := rec.Units[0].Facts
	if facts.Schema.Minor != 1 || facts.Change.Available || len(facts.Change.InputKeys) != 0 {
		t.Fatalf("schema = %v, change = %+v, want unknown keys", facts.Schema, facts.Change)
	}
}

// TestReconcileAsksTheGateService checks a stored gate from before the
// availability check. Its unguarded read must keep the job waiting with an
// error record even when the server does not know the input keys.
func TestReconcileAsksTheGateService(t *testing.T) {
	t.Parallel()

	env := artifactWiring(t)
	made := queuedPlanForGates(t, &env)
	g := gate.Gate{
		Scope: gate.NamespaceScope(env.ns.Name), ID: "legacy", Version: 0,
		DecisionPoint: gate.PointChangePlanned, Condition: `context.change.inputKeys.contains("cidr")`,
		Unless: "", Outcome: gate.OutcomeDeny, Message: "", Mode: gate.ModeEnforce, OnError: gate.OnErrorFail,
		Final: false, Reads: nil, State: "",
		CheckedWith: gate.CheckedWith{
			Engine: "", Schema: gate.SchemaVersion{Subject: string(gate.PointChangePlanned), Major: 1, Minor: 0},
		},
	}
	if _, err := env.store.Gates().Put(t.Context(), g, 0, env.ns.Fence(), namespaceChange(env.ns.Name)); err != nil {
		t.Fatalf("store the legacy gate: %v", err)
	}

	r, err := newJobReconciler(env.svc, env.cfg)
	if err != nil || r == nil {
		t.Fatalf("newJobReconciler = %v, %v, want a reconciler", r, err)
	}

	res, err := r.Reconcile(t.Context())
	if err != nil || res.Waiting != 1 || res.Dispatched != 0 {
		t.Fatalf("Reconcile = %+v, %v, want one waiting job", res, err)
	}

	got, err := env.cfg.jobStore.Get(t.Context(), made.ID)
	if err != nil || got.Wait != job.WaitPlanGates || got.Phases[1].Decision == nil {
		t.Fatalf("job = wait %q, decision %+v, %v; want a stored decision", got.Wait, got.Phases[1].Decision, err)
	}

	checkPlanRecord(t, &env, &got)
}

// checkPlanRecord checks that the decision of the apply phase of j is an error
// with a stored record that names j.
func checkPlanRecord(t *testing.T, env *artifactEnv, j *job.Job) {
	t.Helper()

	d := j.Phases[1].Decision
	if d.Result != gate.ResultError {
		t.Fatalf("result = %q, want error", d.Result)
	}

	rec, err := env.store.Records().Get(t.Context(), env.ns.Name, d.Record)
	if err != nil || rec.Point != gate.PointChangePlanned || rec.Change.ID != string(j.ID) {
		t.Fatalf("record = %+v, %v; want the record of the job", rec, err)
	}

	if len(rec.Units) != 1 || len(rec.Units[0].Gates) != 1 ||
		!strings.Contains(rec.Units[0].Gates[0].Diagnostic, "context.change.available") {
		t.Fatalf("want a diagnostic for the unguarded input keys, got %+v", rec.Units)
	}
}

// wireGateService gives env the gate service of a development server.
func wireGateService(t *testing.T, env *artifactEnv) {
	t.Helper()

	env.cfg.installationKind = installation.KindDev

	gates, err := newStateWriteGates(env.cfg, env.svc.namespaces, env.cfg.authorizer)
	if err != nil || gates.svc == nil {
		t.Fatalf("newStateWriteGates = %v, want a gate service", err)
	}

	env.svc.stateWrite = gates
}

// TestPlanGatesDisabledStarter proves that the gates decide nothing for a
// starter that is disabled or deleted now.
func TestPlanGatesDisabledStarter(t *testing.T) {
	t.Parallel()

	j := plannedJob(t)
	g := planGatesOf(nil)

	starters, ok := g.starters.(fakeStarters)
	if !ok {
		t.Fatal("no fake starters")
	}

	ada := starters["prn-ada"]
	ada.DisabledAt = time.UnixMilli(1)
	starters["prn-ada"] = ada

	if _, err := g.decide(t.Context(), &j, planTestFence()); !errors.Is(err, identity.ErrDenied) {
		t.Fatalf("decide = %v, want ErrDenied", err)
	}

	delete(starters, "prn-ada")

	if _, err := g.decide(t.Context(), &j, planTestFence()); !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("decide with a deleted starter = %v, want ErrNotFound", err)
	}
}

// TestJobsAPIReadsTheDecisionRecords proves that the jobs API of a server that
// keeps gates gets the reader of the decision records.
func TestJobsAPIReadsTheDecisionRecords(t *testing.T) {
	t.Parallel()

	env := artifactWiring(t)

	var config jobsapi.Config
	if err := addOptionalPorts(&config, env.svc, env.cfg); err != nil {
		t.Fatalf("addOptionalPorts: %v", err)
	}

	if config.Decisions == nil {
		t.Fatal("the jobs API names no gate of a plan decision")
	}
}

// TestPlanGatesFactsOfTheJob proves that each source and each operation of a job
// reaches the gates as its own value. A wrong value lets a gate on it pass.
func TestPlanGatesFactsOfTheJob(t *testing.T) {
	t.Parallel()

	for source, want := range map[job.SourceKind]gate.SourceKind{
		job.SourceAPI: "api", job.SourceAgent: "agent", job.SourceForge: "forge",
		job.SourceSelfService: "self-service", job.SourceSchedule: "schedule", job.SourceTrigger: "trigger",
	} {
		j := plannedJob(t)
		j.Source = source

		c, err := planGatesOf(nil).change(t.Context(), &j, planTestFence())
		if err != nil || c.Source.Kind != want {
			t.Errorf("source %s = %q, %v, want %q", source, c.Source.Kind, err, want)
		}
	}

	for operation, want := range map[job.Operation]gate.OperationKind{
		job.OperationApply: "apply", job.OperationDestroy: "destroy", job.OperationRefresh: "refresh",
	} {
		j := plannedJob(t)
		j.Spec.Operation = operation

		c, err := planGatesOf(nil).change(t.Context(), &j, planTestFence())
		if err != nil || c.Operation != want {
			t.Errorf("operation %s = %q, %v, want %q", operation, c.Operation, err, want)
		}
	}
}

// TestPlanGatesRenamedStarter proves that the gates get the current name of the
// starter as the subject and as the author.
func TestPlanGatesRenamedStarter(t *testing.T) {
	t.Parallel()

	j := plannedJob(t)
	j.StartedBy = "ada-before"

	c, err := planGatesOf(nil).change(t.Context(), &j, planTestFence())
	if err != nil || c.Subject.ID != "ada" || c.Author != "ada" {
		t.Fatalf("subject %q, author %q, %v, want ada", c.Subject.ID, c.Author, err)
	}
}

// TestPlanGatesNameTheCause proves that a job that the gates can never get names
// its cause, and that a fault of the store does not.
func TestPlanGatesNameTheCause(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		edit func(*job.Job)
		want error
	}{
		"deleted":                       {func(j *job.Job) { j.StartedByID = "prn-gone" }, job.ErrPlanStarter},
		"replaced":                      {func(j *job.Job) { j.StartedByID = "" }, job.ErrPlanStarter},
		"no credential":                 {func(j *job.Job) { j.StartedWith = "" }, job.ErrPlanCredential},
		"server credential of a person": {func(j *job.Job) { j.StartedWith = identity.CredentialServer }, job.ErrPlanStarter},
	} {
		j := plannedJob(t)
		tc.edit(&j)

		if _, err := planGatesOf(nil).change(t.Context(), &j, planTestFence()); !errors.Is(err, tc.want) {
			t.Errorf("%s: change = %v, want %v", name, err, tc.want)
		}
	}

	j := plannedJob(t)
	if err := starterError(&j, errJobStoreDown); errors.Is(err, job.ErrPlanStarter) {
		t.Errorf("a store fault = %v, want no cause of the starter", err)
	}
}
