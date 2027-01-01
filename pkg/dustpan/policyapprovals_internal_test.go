package dustpan

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// The two named people can also fill the unrestricted slot. Neither can
// sign twice. The last signature lets the store detect the stale plan.
func TestLivePlanApprovals(t *testing.T) {
	t.Parallel()
	onEachRenameStore(t, checkLivePlanApprovals)
}

func checkLivePlanApprovals(t *testing.T, e *renameEnv) {
	t.Helper()
	id := followsWorkspace(t, e.store, e.ns)
	j := queueReviewedPlan(t, e, id)
	bound := j.Phases[0].Plan.Binding()
	createPrincipals(t, e.store, j.CreatedAt, "carol", "dan", "eve")
	addLiveDefaults(t, e, j.Spec.Unit)
	if res := e.reconcile(t); res.Gated != 1 || res.Dispatched != 0 {
		t.Fatalf("reconcile = %+v", res)
	}
	checkPlanWait(t, e, bound, 0)
	svc, err := newJobService(e.svc, e.cfg)
	if err != nil || svc == nil {
		t.Fatalf("newJobService: %v", err)
	}
	approve := func(subject string) (job.Job, error) {
		var actor job.Actor
		actor.Principal.Subject = subject
		actor.Principal.Kind = identity.KindPerson
		actor.Principal.Credential = identity.CredentialSession
		return svc.Approve(t.Context(), actor, j.ID, job.VerdictApprove, bound, "")
	}
	for i, name := range []string{"carol", "dan"} {
		if _, err = approve(name); err != nil {
			t.Fatalf("approve as %s: %v", name, err)
		}
		checkPlanWait(t, e, bound, i+1)
	}
	if _, err = approve("carol"); !errors.Is(err, job.ErrAlreadyApproved) {
		t.Fatalf("repeat approval = %v", err)
	}
	checkPlanWait(t, e, bound, 2)

	// The workspace gets its first state while the job waits for the third person.
	followsFinal(t, e.store, e.ns, id, 1)
	signed, err := approve("eve")
	if err != nil || signed.State != job.StateQueued || len(signed.Phases[1].Approvals) != 3 {
		t.Fatalf("last approval = %s, %v", signed.State, err)
	}
	checkPlanSignatures(t, &signed, bound)
	checkReplannedJob(t, e, bound)
}

func checkPlanSignatures(t *testing.T, j *job.Job, bound job.PlanBinding) {
	t.Helper()
	named := string(gate.ScopedDefaultRequirement(gate.NamespaceScope(j.Spec.Unit.Namespace())))
	for i, subject := range []string{"carol", "dan", "eve"} {
		a := &j.Phases[1].Approvals[i]
		if a.Subject != subject || a.Plan == nil || *a.Plan != bound {
			t.Fatalf("signature %d: subject %q, plan %+v", i, a.Subject, a.Plan)
		}
		if !slices.Contains(a.For, string(gate.DefaultRequirement())) ||
			slices.Contains(a.For, named) != (subject != "eve") {
			t.Fatalf("requirements of %s = %v", subject, a.For)
		}
	}
}

func checkReplannedJob(t *testing.T, e *renameEnv, bound job.PlanBinding) {
	t.Helper()
	got := e.wantJob(t, job.StateQueued)
	p, a := got.Phases[0], got.Phases[1]
	if got.Current != 0 || p.Plan != nil || len(p.Earlier) != 1 || p.Earlier[0].Plan != bound.Plan {
		t.Fatalf("after replan: phase %d, attempts %d", got.Current, len(p.Earlier))
	}
	if a.Operation != "" || a.Decision != nil || len(a.Approvals) != 0 {
		t.Fatalf("after replan: operation %q, decision %+v, approvals %d", a.Operation, a.Decision, len(a.Approvals))
	}
}

func checkPlanWait(t *testing.T, e *renameEnv, bound job.PlanBinding, count int) {
	t.Helper()
	got := e.wantJob(t, job.StateAwaitingApproval)
	p := got.Phases[1]
	if got.Current != 1 || p.Operation != "" || len(p.Approvals) != count || len(p.Gates) != 2 {
		t.Fatalf("phase %d, operation %q, approvals %d, gates %d, want wait with %d approvals and two gates",
			got.Current, p.Operation, len(p.Approvals), len(p.Gates), count)
	}
	if p.Decision == nil || p.Decision.Result != gate.ResultAllow || p.Decision.Plan != bound {
		t.Fatalf("plan decision = %+v", p.Decision)
	}
}

func queueReviewedPlan(t *testing.T, e *renameEnv, id workspace.ID) job.Job {
	t.Helper()
	clock, ok := e.cfg.namespaceStore.(blob.DatabaseClock)
	if !ok {
		t.Fatal("the store has no database clock")
	}
	now, err := clock.DatabaseNow(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	e.cfg.now = func() time.Time { return now }
	e.cfg.installationKind = installation.KindProduction
	if _, err := e.store.ClaimKind(t.Context(), e.cfg.installationKind); err != nil {
		t.Fatal(err)
	}
	gates, err := newStateWriteGates(e.cfg, e.svc.namespaces, e.cfg.authorizer)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.stateWrite, e.svc.gates = gates, gates.svc
	unit, err := identity.UnitObject("opentofu", e.ns.Name, "source")
	if err != nil {
		t.Fatal(err)
	}
	var plan job.PlanRef
	plan.ID, plan.ItemKey, plan.CreatedAt = "pln-reviewed", secret.NewItemKeyID(), now
	var part job.PlanPart
	part.Kind, part.Size, part.Secret, part.SHA256 = job.OutputPlanApply, 1, true, strings.Repeat("a", 64)
	plan.Parts = []job.PlanPart{part}
	var logRef job.LogRef
	var phase job.Phase
	phase.Kind = job.PhaseApply
	j := artifactRouteJobValue(t, e.ns.Name, logRef)
	j.Spec.Operation, j.Spec.Unit, j.Current = job.OperationApply, unit.WithUnitID(id.String()), 1
	createPrincipals(t, e.store, e.ns.CreatedAt, "al")
	j.StartedByID = "prn-al"
	j.StartedWith = identity.CredentialAccessToken
	j.Phases[0].Plan = &plan
	j.Phases = append(j.Phases, phase)
	made, _, err := e.cfg.jobStore.Create(t.Context(), j, nil, e.ns.Fence(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return made
}

func addLiveDefaults(t *testing.T, e *renameEnv, unit identity.Object) {
	t.Helper()
	scope, err := gate.UnitScope(unit.Namespace(), unit.Tool(), unit.UnitName())
	if err != nil {
		t.Fatal(err)
	}
	store, ok := e.cfg.namespaceStore.(gate.Store)
	if !ok {
		t.Fatal("the store keeps no gates")
	}
	var named, anyone gate.ApprovalDefault
	named.Scope, named.Count = gate.NamespaceScope(e.ns.Name), 2
	named.Approvers.Users = []string{"carol", "dan"}
	named.Approvers.UserIDs = []string{"prn-carol", "prn-dan"}
	anyone.Scope, anyone.Count = scope, 1
	for _, d := range []*gate.ApprovalDefault{&named, &anyone} {
		_, err = store.Settings().PutApprovalDefault(t.Context(), *d, 0, e.ns.Fence(), namespaceChange(e.ns.Name))
		if err != nil {
			t.Fatal(err)
		}
	}
}
