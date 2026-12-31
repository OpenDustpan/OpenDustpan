package job_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// stubStore is a job.Store and a job.StartDenier that the config checks never
// call.
type stubStore struct {
	job.Store
}

// DenyStart implements job.StartDenier.
func (stubStore) DenyStart(context.Context, namespace.Fence, audit.Entry) error { return nil }

// noDenierStore is a job.Store that records no denied change: it is no
// job.StartDenier.
type noDenierStore struct {
	job.Store
}

// stubNamespaces is a job.NamespaceReader that the config checks never call.
type stubNamespaces struct{}

// GetNamespace implements job.NamespaceReader.
func (stubNamespaces) GetNamespace(context.Context, namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{}, namespace.ErrNotFound
}

// reconcilerConfig returns a valid config that change then edits.
func reconcilerConfig(change func(*job.ReconcilerConfig)) job.ReconcilerConfig {
	cfg := job.ReconcilerConfig{
		Reviews: nil,
		Recheck: nil,
		Store:   stubStore{Store: nil}, Principal: principal.Housekeeping(reconcilePurpose()), Authorizer: allowAll{},
		Namespaces: stubNamespaces{}, QueueTimeout: 0, DispatchTimeout: 0,
		StateTimeout: 0, MaxPlanAge: 0, Approvers: gate.ApproverPolicy{Production: true, IsDev: nil},
		FreshGuard: freshstep.Guard{}, Batch: 0,
		Now: nil, Log: nil,
		DecidePlan: nil,
	}

	change(&cfg)

	return cfg
}

func TestNewReconcilerChecksItsConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(*job.ReconcilerConfig)
		valid  bool
	}{
		{"defaults", func(*job.ReconcilerConfig) {}, true},
		{"no store", func(c *job.ReconcilerConfig) { c.Store = nil }, false},
		{"a store that records no denied change", func(c *job.ReconcilerConfig) {
			c.Store = noDenierStore{Store: nil}
		}, false},
		{"no namespace reader", func(c *job.ReconcilerConfig) { c.Namespaces = nil }, false},
		{"no principal", func(c *job.ReconcilerConfig) { c.Principal.Subject = "" }, false},
		{"no authorizer", func(c *job.ReconcilerConfig) { c.Authorizer = nil }, false},
		{"negative queue timeout", func(c *job.ReconcilerConfig) { c.QueueTimeout = -time.Second }, false},
		{"negative dispatch timeout", func(c *job.ReconcilerConfig) { c.DispatchTimeout = -time.Second }, false},
		{"negative state timeout", func(c *job.ReconcilerConfig) { c.StateTimeout = -time.Second }, false},
		{"negative plan age", func(c *job.ReconcilerConfig) { c.MaxPlanAge = -time.Second }, false},
		{"negative batch", func(c *job.ReconcilerConfig) { c.Batch = -1 }, false},
		{"set timeouts", func(c *job.ReconcilerConfig) { c.QueueTimeout = time.Hour; c.Batch = 5 }, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r, err := job.NewReconciler(reconcilerConfig(tt.change))

			if tt.valid && (err != nil || r == nil) {
				t.Fatalf("NewReconciler = %v, %v; want a reconciler", r, err)
			}

			if !tt.valid && !errors.Is(err, job.ErrInvalid) {
				t.Fatalf("NewReconciler = %v, want ErrInvalid", err)
			}
		})
	}
}

func noDefaults(context.Context, *job.Job) (job.Decision, error) {
	return job.Decision{Allow: true, Reason: "", Gates: nil, PolicyVersion: ""}, nil
}

// A store can support dispatch and denial without the gate write.
type withoutDefaultWriter struct {
	job.Store
	job.StartDenier
	job.FreezeStore
}

func TestReconcileRechecksTheDefaultsFailsOnMain(t *testing.T) {
	t.Parallel()
	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name          string
		read          func(context.Context, *job.Job) (job.Decision, error)
		withoutWriter bool
		holdErr       error
		// held is the number of entries that come with the wait.
		held int
	}{
		{"missing", nil, false, nil, 1},
		{"missing writer", decisionFor(job.PhaseApply, "default"), true, nil, 0},
		{"failed", func(context.Context, *job.Job) (job.Decision, error) {
			return job.Decision{Allow: true, Reason: "", Gates: nil, PolicyVersion: ""}, errFreezeReadBroken
		}, false, nil, 1},
		{"failed and the wait not stored", func(context.Context, *job.Job) (job.Decision, error) {
			return job.Decision{Allow: true, Reason: "", Gates: nil, PolicyVersion: ""}, errFreezeReadBroken
		}, false, job.ErrConflict, 0},
		{"deny", func(context.Context, *job.Job) (job.Decision, error) {
			return job.Decision{Allow: false, Reason: "private input", Gates: nil, PolicyVersion: ""}, nil
		}, false, nil, 1},
		{"foreign", decisionFor(job.PhaseApply, "default/namespace/other"), false, nil, 1},
		{"wrong phase", decisionFor(job.PhaseDeliver, "default"), false, nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := new(queuedStore)
			s.queued = *newFreezeJob(unit.WithUnitID("unt-abc"))
			s.holdErr = tc.holdErr
			cfg := reconcilerConfig(func(c *job.ReconcilerConfig) {
				store := defaultsFixture(s)
				c.Store = store
				if tc.withoutWriter {
					c.Store = withoutDefaultWriter{Store: store, StartDenier: store, FreezeStore: store}
				}
				c.Namespaces = acmeNamespaces{}
				c.Recheck = tc.read
				c.Now = freezeTestNow
			})
			r, err := job.NewReconciler(cfg)
			if err != nil {
				t.Fatal(err)
			}
			res, err := r.Reconcile(t.Context())
			if err != nil || res != reconcileResult(0, 1) || s.applied.Load() != 0 {
				t.Fatalf("recheck: %+v %v", res, err)
			}
			checkRecheckEntries(t, s, tc.held, cfg.Principal.Subject)
		})
	}
}

// TestRecheckKeepsAShownWait proves that a job that already shows the
// approval default wait gets the denied entry only, with no new version.
func TestRecheckKeepsAShownWait(t *testing.T) {
	t.Parallel()
	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}
	s := new(queuedStore)
	s.queued = *newFreezeJob(unit.WithUnitID("unt-abc"))
	s.queued.Wait = job.WaitApprovalDefaults
	cfg := reconcilerConfig(func(c *job.ReconcilerConfig) {
		c.Store = defaultsFixture(s)
		c.Namespaces = acmeNamespaces{}
		c.Recheck = func(context.Context, *job.Job) (job.Decision, error) {
			return job.Decision{Allow: true, Reason: "", Gates: nil, PolicyVersion: ""}, errFreezeReadBroken
		}
		c.Now = freezeTestNow
	})
	r, err := job.NewReconciler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.Reconcile(t.Context())
	if err != nil || res != reconcileResult(0, 1) || s.applied.Load() != 0 || len(s.held) != 0 {
		t.Fatalf("recheck: %+v %v, held %d", res, err, len(s.held))
	}
	checkDefaultRefusal(t, s, cfg.Principal.Subject)
}

func decisionFor(kind job.PhaseKind, name string) func(context.Context, *job.Job) (job.Decision, error) {
	return func(context.Context, *job.Job) (job.Decision, error) {
		var g job.Gate
		g.Name, g.Type, g.Approvals = name, job.GateApproval, 1
		if name != "default" {
			g.Users, g.UserIDs = []string{"bo"}, []string{"prn-bo"}
		}

		var d job.Decision
		d.Allow = true
		d.Gates = map[job.PhaseKind][]job.Gate{kind: {g}}

		return d, nil
	}
}

func defaultsFixture(s *queuedStore) freezingStore {
	var store freezingStore
	store.queuedStore = s
	return store
}

// RequireDefaults records every attempted gate write, including a write
// that the real adapter would refuse.
func (s *queuedStore) RequireDefaults(context.Context, *job.Job, []job.Gate, namespace.Fence, audit.Entry) error {
	s.applied.Add(1)
	return s.denyErr
}

// Hold records the entry of a wait. The entry of a freeze is a denial of the
// dispatch too, so it goes to the denials.
func (s *queuedStore) Hold(
	ctx context.Context, _ *job.Job, h job.WaitHold, f namespace.Fence, e audit.Entry,
) error {
	if s.holdErr != nil {
		return s.holdErr
	}

	s.holds = append(s.holds, h)

	if h.Reason == job.WaitFrozen {
		return s.DenyStart(ctx, f, e)
	}

	s.held = append(s.held, e)

	return nil
}

func TestRecheckNeedsCurrentAuthority(t *testing.T) {
	t.Parallel()
	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	s := new(queuedStore)
	s.queued = *newFreezeJob(unit)
	cfg := reconcilerConfig(func(c *job.ReconcilerConfig) {
		c.Store = defaultsFixture(s)
		c.Namespaces = acmeNamespaces{}
		c.Recheck = decisionFor(job.PhaseApply, "default")
		c.Now = freezeTestNow
		c.Authorizer = denyingAuthorizer{}
	})
	r, err := job.NewReconciler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.Reconcile(t.Context())
	want := reconcileResult(0, 0)
	want.Failed = 1
	if err != nil || res != want || s.applied.Load() != 0 {
		t.Fatalf("denied: %+v %v", res, err)
	}
	checkDeniedCount(t, s, 1)
	e := s.denied[0]
	if e.Outcome != audit.OutcomeDenied || e.Namespace != "acme" || e.JobID != string(s.queued.ID) ||
		e.Object != unit.String() ||
		e.Action != string(identity.ActionJobReconcile) ||
		e.Reason != job.ReconcileName+": denied: "+cfg.Principal.Subject+" may not "+string(
			identity.ActionJobReconcile,
		) {
		t.Fatal("wrong authority denial")
	}
}

func TestQueuedDefaultsKeepRestrictions(t *testing.T) {
	t.Parallel()
	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}
	j := newFreezeJob(unit)
	var g job.Gate
	g.Name, g.Type, g.Approvals = "default/namespace/acme", job.GateApproval, 2
	g.Groups, g.GroupIDs = []string{"team"}, []string{"grp-team"}
	j.Phases[0].Gates = []job.Gate{g, job.ConfirmationGate(false)}
	var signature job.Approval
	signature.Subject = "bo"
	signature.For = []string{g.Name}
	j.Phases[0].Approvals = []job.Approval{signature}
	for _, count := range []int{0, 1, 2, 3} {
		var defaults []job.Gate
		if count > 0 {
			d := g
			d.Approvals = count
			defaults = []job.Gate{d}
		}
		got, changed, err := job.QueuedDefaults(j, defaults)
		if err != nil || changed != (count > 2) || len(got) != 2 || got[0].Approvals != max(2, count) ||
			got[0].GroupIDs[0] != "grp-team" ||
			got[1].Type != job.GateConfirmation ||
			j.Phases[0].Gates[0].Approvals != 2 {
			t.Fatalf("count %d: changed %v, error %v", count, changed, err)
		}
	}
	checkIncompatibleDefaults(t, j, &g)
}

// TestQueuedDefaultsAddAMachineRequirement proves that a new default that names
// a machine only reaches a queued job, and that a copy of the gates of a job
// shares no list with it.
func TestQueuedDefaultsAddAMachineRequirement(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	var d job.Gate
	d.Name, d.Type, d.Approvals = "default/namespace/acme", job.GateApproval, 1
	d.MachineIDs = []string{"prn-machine"}

	j := newFreezeJob(unit)
	j.Phases[0].Gates = nil

	got, changed, err := job.QueuedDefaults(j, []job.Gate{d})
	if err != nil || !changed || len(got) != 1 || !got[0].NamesMachine("prn-machine") {
		t.Fatalf("QueuedDefaults = %+v, %v, %v; want the gate of the machine", got, changed, err)
	}

	clone := job.CloneGates(got)
	clone[0].MachineIDs[0] = "prn-other"

	if !got[0].NamesMachine("prn-machine") {
		t.Fatal("a change of the copy changed the gate")
	}
}

func checkIncompatibleDefaults(t *testing.T, j *job.Job, g *job.Gate) {
	t.Helper()
	for _, tc := range []struct {
		name   string
		change func(*job.Gate)
	}{
		{"replaced group", func(d *job.Gate) { d.GroupIDs = []string{"grp-other"} }},
		{"plan", func(d *job.Gate) { d.BindPlan = true }},
		{"self", func(d *job.Gate) { d.AllowSelf = true }},
		{"humans only", func(d *job.Gate) { d.HumansOnly = true }},
		{"another machine", func(d *job.Gate) { d.MachineIDs = []string{"prn-machine"} }},
		{"no group ID", func(d *job.Gate) { d.GroupIDs = nil }},
	} {
		d := *g
		tc.change(&d)
		got, changed, err := job.QueuedDefaults(j, []job.Gate{d})
		if !errors.Is(err, job.ErrInvalid) || changed || got != nil {
			t.Fatalf("%s: accepted an incompatible gate", tc.name)
		}
	}
}

func TestQueuedDefaultsCheckStoredBinding(t *testing.T) {
	t.Parallel()
	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}
	j := newFreezeJobOf(unit, "queued-apply", job.OperationApply)
	j.Current = 1
	j.Phases[0].Plan = new(job.PlanRef)
	j.Phases[0].Plan.ID = "pln-abc"
	var a job.Approval
	binding := j.Phases[0].Plan.Binding()
	a.Plan = &binding
	j.Phases[1].Approvals = []job.Approval{a}
	if _, _, err := job.QueuedDefaults(j, nil); err != nil {
		t.Fatal(err)
	}
	binding.Plan = "pln-other"
	if _, _, err := job.QueuedDefaults(j, nil); !errors.Is(err, job.ErrInvalid) {
		t.Fatal("wrong plan binding accepted")
	}
	j.Phases[1].Approvals[0].Plan = nil
	if _, _, err := job.QueuedDefaults(j, nil); !errors.Is(err, job.ErrInvalid) {
		t.Fatal("missing plan binding accepted")
	}
}

// checkRecheckEntries checks the one denied entry of a failed recheck. held
// entries come with the wait in the job: a store with the gate writer shows
// the wait. Any other store, and a failed write of the wait, give the entry
// alone.
func checkRecheckEntries(t *testing.T, s *queuedStore, held int, subject string) {
	t.Helper()

	if len(s.held) != held {
		t.Fatalf("held = %d, want %d", len(s.held), held)
	}

	if held > 0 {
		takeHeld(t, s)
	}

	if len(s.held) != 0 {
		t.Fatalf("held = %d, want none", len(s.held))
	}

	checkDefaultRefusal(t, s, subject)
}

// takeHeld fails the test unless the store holds the entry of the approval
// default wait and no entry without the wait. It moves the entry to the
// denials, for checkDefaultRefusal.
func takeHeld(t *testing.T, s *queuedStore) {
	t.Helper()

	if len(s.denied) != 0 || len(s.held) != 1 {
		t.Fatalf("denials = %d, held = %d; want the entry with the wait only", len(s.denied), len(s.held))
	}

	s.denied, s.held = s.held, nil
}

func checkDefaultRefusal(t *testing.T, s *queuedStore, subject string) {
	t.Helper()

	checkDeniedCount(t, s, 1)
	e := &s.denied[0]
	unit := s.queued.Spec.Unit
	if e.Outcome != audit.OutcomeDenied || e.JobID != string(s.queued.ID) || e.Namespace != unit.Namespace() ||
		e.Object != unit.String() || e.ObjectID != unit.UnitID() || e.Subject != subject ||
		e.Action != string(identity.ActionJobReconcile) || e.Kind != audit.KindChange ||
		e.Reason != job.ReconcileName+": cannot verify the approval defaults" {
		t.Fatal("wrong denial")
	}
}

func TestReconcileRefusesAJobWithOtherPhases(t *testing.T) {
	t.Parallel()
	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}
	s := new(queuedStore)
	// The current phase is a plan, which changes nothing, so the recheck
	// of the defaults does not run for it. The stored phases belong to an
	// apply, but the spec names a refresh.
	s.queued = *newFreezeJobOf(unit.WithUnitID("unt-abc"), "", job.OperationApply)
	s.queued.Spec.Operation = job.OperationRefresh
	cfg := reconcilerConfig(func(c *job.ReconcilerConfig) {
		c.Store = defaultsFixture(s)
		c.Namespaces = acmeNamespaces{}
		c.Recheck = noDefaults
		c.Now = freezeTestNow
	})
	r, err := job.NewReconciler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.Reconcile(t.Context())
	if err != nil || res != reconcileResult(0, 1) || s.applied.Load() != 0 {
		t.Fatalf("other phases: %+v %v", res, err)
	}
	takeHeld(t, s)
	checkDefaultRefusal(t, s, cfg.Principal.Subject)
}

func TestQueuedDefaultsRefusesAnInvalidJob(t *testing.T) {
	t.Parallel()
	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}
	var d job.Gate
	d.Name, d.Type, d.Approvals = string(gate.DefaultRequirement()), job.GateApproval, 1
	if _, changed, err := job.QueuedDefaults(newFreezeJob(unit), []job.Gate{d}); err != nil || !changed {
		t.Fatalf("valid job: changed %v, error %v", changed, err)
	}
	for _, tc := range []struct {
		name string
		edit func(*job.Job)
	}{
		{"nil", nil},
		{"awaiting approval", func(j *job.Job) { j.State = job.StateAwaitingApproval }},
		{"dispatched", func(j *job.Job) { j.State = job.StateDispatched }},
		{"negative phase", func(j *job.Job) { j.Current = -1 }},
		{"no phase left", func(j *job.Job) { j.Current = len(j.Phases) }},
		{"no starter", func(j *job.Job) { j.StartedBy = "" }},
		{"claimed", func(j *job.Job) { j.Phases[j.Current].Claims = 1 }},
		{"operation", func(j *job.Job) { j.Phases[j.Current].Operation = "op-abc" }},
		{"executor", func(j *job.Job) { j.Phases[j.Current].Executor = "run-abc" }},
		{"other phases", func(j *job.Job) { j.Spec.Operation = job.OperationApply }},
		{"signed for a new requirement", func(j *job.Job) {
			var a job.Approval
			a.Subject = "bo"
			a.For = []string{d.Name}
			j.Phases[j.Current].Approvals = []job.Approval{a}
		}},
	} {
		var j *job.Job
		if tc.edit != nil {
			j = newFreezeJob(unit)
			tc.edit(j)
		}
		got, changed, err := job.QueuedDefaults(j, []job.Gate{d})
		if !errors.Is(err, job.ErrInvalid) || changed || got != nil {
			t.Fatalf("%s: changed %v, error %v", tc.name, changed, err)
		}
	}
	j := newFreezeJobOf(unit, "", job.OperationApply)
	if _, _, err := job.QueuedDefaults(j, []job.Gate{d}); !errors.Is(err, job.ErrInvalid) {
		t.Fatalf("plan phase: %v", err)
	}
}
