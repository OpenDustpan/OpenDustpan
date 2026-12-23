package dustpan

import (
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
)

const (
	renameOld = "web/prod"
	renameNew = "web/live"
	renameID  = "stk-prod"
	reuseID   = "stk-again"
)

// renameEnv is a server wiring over one built-in store, with one stack.
type renameEnv struct {
	store *BuiltinStore
	cfg   *settings
	svc   services
	ns    namespace.Namespace
	unit  identity.Object
}

// onEachRenameStore runs test on SQLite and on PostgreSQL.
func onEachRenameStore(t *testing.T, test func(t *testing.T, e *renameEnv)) {
	t.Helper()

	for name, open := range map[string]func(t *testing.T) *BuiltinStore{
		"sqlite": openSQLiteForJobTokens, "postgres": openPostgresForJobTokens,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			test(t, newRenameEnv(t, open(t)))
		})
	}
}

func newRenameEnv(t *testing.T, st *BuiltinStore) *renameEnv {
	t.Helper()

	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close the store: %v", err)
		}
	})

	cfg := defaultSettings()
	WithBuiltinStore(st)(cfg)

	if err := applyBuiltinStore(cfg); err != nil {
		t.Fatalf("apply the store: %v", err)
	}

	cfg.authorizer = allowAllAuthorizer{}

	ns := createCollectionNamespace(t, st, time.Now().UTC().Truncate(time.Millisecond))

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: cfg.now, Installation: "eu-west"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	_, gates, err := newCollectionAndGateServices(cfg, namespaces)
	if err != nil {
		t.Fatalf("gate service: %v", err)
	}

	var svc services

	svc.namespaces, svc.stateWrite = namespaces, gates

	return &renameEnv{store: st, cfg: cfg, svc: svc, ns: ns, unit: seedStack(t, st, ns, renameOld, renameID)}
}

// create stores a queued apply job of the stack, with a stored plan.
func (e *renameEnv) create(t *testing.T) job.Job {
	t.Helper()

	var (
		logRef job.LogRef
		phase  job.Phase
	)

	phase.Kind = job.PhaseApply

	made := time.Now().UTC().Truncate(time.Millisecond)

	j := artifactRouteJobValue(t, e.ns.Name, logRef)
	j.Spec.Operation, j.Spec.Unit, j.Spec.Pool, j.Current = job.OperationApply, e.unit, "ci", 1
	j.Phases = append(j.Phases, phase)
	j.Phases[0].Plan = &job.PlanRef{
		ID: "pln-rename", ItemKey: secret.NewItemKeyID(), StateVersion: "",
		Parts: []job.PlanPart{
			{Kind: job.OutputPlanApply, Size: 1, SHA256: "a1", Secret: true, StoredSize: 0, StoredMD5: ""},
		},
		CreatedAt: made, ExpiresAt: made.Add(time.Hour), RedactedAt: time.Time{},
	}

	created, _, err := e.cfg.jobStore.Create(t.Context(), j, nil, e.ns.Fence(), nil)
	if err != nil {
		t.Fatalf("create the job: %v", err)
	}

	return created
}

// rename gives the stack its new name.
func (e *renameEnv) rename(t *testing.T) {
	t.Helper()

	ref, next := e.ref(t, renameOld), e.ref(t, renameNew)
	entry := nsChange(e.ns.CreatedAt, e.ns.Name, "pulumi:acme/"+renameOld)

	if err := e.store.RenameStack(t.Context(), ref, next.Stack, e.ns.Fence(), entry); err != nil {
		t.Fatalf("rename %s to %s: %v", renameOld, renameNew, err)
	}
}

func (e *renameEnv) ref(t *testing.T, name string) stack.Ref {
	t.Helper()

	project, short, _ := strings.Cut(name, "/")

	ref, err := stack.ParseRef(e.ns.Name.String(), project, short)
	if err != nil {
		t.Fatalf("stack ref %s: %v", name, err)
	}

	return ref
}

// needApprovals saves an approval default of count approvals on the stack name.
func (e *renameEnv) needApprovals(t *testing.T, name string, count int) {
	t.Helper()

	scope, err := gate.UnitScope(e.ns.Name, "pulumi", name)
	if err != nil {
		t.Fatalf("scope: %v", err)
	}

	store, ok := e.cfg.namespaceStore.(gate.Store)
	if !ok {
		t.Fatal("the store keeps no gates")
	}

	var d gate.ApprovalDefault

	d.Scope, d.Count = scope, count

	entry := nsChange(e.ns.CreatedAt, e.ns.Name, "approval-default")
	if _, err = store.Settings().PutApprovalDefault(t.Context(), d, 0, e.ns.Fence(), entry); err != nil {
		t.Fatalf("save the approval default of %s: %v", name, err)
	}
}

func (e *renameEnv) reconcile(t *testing.T) job.ReconcileResult {
	t.Helper()

	r, err := newJobReconciler(e.svc, e.cfg)
	if err != nil || r == nil {
		t.Fatalf("newJobReconciler = %v, %v, want a reconciler", r, err)
	}

	res, err := r.Reconcile(t.Context())
	if err != nil {
		t.Fatalf("Reconcile = %v", err)
	}

	return res
}

// wantJob reads the job and checks its state.
func (e *renameEnv) wantJob(t *testing.T, state job.State) job.Job {
	t.Helper()

	got, err := e.cfg.jobStore.Get(t.Context(), artifactRouteJob)
	if err != nil {
		t.Fatalf("read the job: %v", err)
	}

	if got.State != state {
		t.Fatalf("job = %s, wait %q, reason %q; want %s", got.State, got.Wait, got.Reason, state)
	}

	return got
}

// approve records one approval of the job by a person, bound to its plan.
func (e *renameEnv) approve(t *testing.T, j *job.Job) {
	t.Helper()

	binding := j.Phases[0].Plan.Binding()

	var c job.Change

	c.Job, c.Version, c.Event = j.ID, j.Version, job.EventApproved
	c.Approval = &job.Approval{
		Gate: job.GateApproval, For: []string{j.Phases[1].Gates[0].Name}, Subject: "bo", Agent: "",
		Verdict: job.VerdictApprove, Comment: "ok", Plan: &binding, At: time.Now().UTC(), Auth: "", AuthAt: time.Time{},
	}

	entries := []audit.Entry{nsChange(e.ns.CreatedAt, e.ns.Name, "approve")}
	if _, err := e.cfg.jobStore.Apply(t.Context(), c, e.ns.Fence(), entries); err != nil {
		t.Fatalf("approve: %v", err)
	}
}

// claim polls once for the job pool, with the claim guard of the server.
func (e *renameEnv) claim(t *testing.T) job.Assignment {
	t.Helper()

	guard, err := claimGates(e.cfg, e.svc.stateWrite)
	if err != nil {
		t.Fatalf("claim gates: %v", err)
	}

	a, err := e.cfg.jobClaimer(guard).Claim(t.Context(), job.ClaimRequest{
		Owner: "rn-1", Kinds: []durable.Kind{job.RunnerKind("ci")}, MaxVersions: nil, Lease: time.Minute, Labels: nil,
	})
	if err != nil {
		t.Fatalf("claim: %v", err)
	}

	return a
}

// TestRenamedStackKeepsItsQueuedJob proves that a rename does not stop a queued job:
// the reconcile dispatches it, and a runner gets it with the stable ID of the stack.
//
// Removal test: compare the name of the inventory entry in queuedMembership.
func TestRenamedStackKeepsItsQueuedJob(t *testing.T) {
	t.Parallel()

	onEachRenameStore(t, func(t *testing.T, e *renameEnv) {
		t.Helper()

		e.create(t)
		e.rename(t)

		if res := e.reconcile(t); res.Dispatched != 1 || res.Waiting != 0 {
			t.Fatalf("Reconcile = %+v, want one dispatched job", res)
		}

		e.wantJob(t, job.StateDispatched)

		if a := e.claim(t); a.Job.Spec.Unit.UnitID() != renameID {
			t.Fatalf("the runner got the unit %q, want %q", a.Job.Spec.Unit.UnitID(), renameID)
		}
	})
}

// TestRenamedStackKeepsItsDispatchedJob proves that a runner still gets a job that
// waited for it when the stack got another name.
func TestRenamedStackKeepsItsDispatchedJob(t *testing.T) {
	t.Parallel()

	onEachRenameStore(t, func(t *testing.T, e *renameEnv) {
		t.Helper()

		e.create(t)
		e.reconcile(t)
		e.wantJob(t, job.StateDispatched)
		e.rename(t)

		if a := e.claim(t); a.Job.ID != artifactRouteJob || a.Job.Spec.Unit.UnitID() != renameID {
			t.Fatalf("claim = job %s of unit %q, want the job of %q", a.Job.ID, a.Job.Spec.Unit.UnitID(), renameID)
		}
	})
}

// TestRenamedStackKeepsItsApproval proves that a rename before or after the approval
// keeps the requirement of the stack and the approval of its plan.
func TestRenamedStackKeepsItsApproval(t *testing.T) {
	t.Parallel()

	for _, renamedAt := range []job.State{job.StateAwaitingApproval, job.StateQueued} {
		t.Run("renamed while "+string(renamedAt), func(t *testing.T) {
			t.Parallel()

			onEachRenameStore(t, func(t *testing.T, e *renameEnv) {
				t.Helper()

				approvedAcrossRename(t, e, renamedAt)
			})
		})
	}
}

// approvedAcrossRename approves the job and renames the stack while the job is in the
// state renamedAt: it waits for the approval, or it is queued with an approved plan. It
// checks that the reconcile dispatches the job with its approval.
func approvedAcrossRename(t *testing.T, e *renameEnv, renamedAt job.State) {
	t.Helper()

	e.needApprovals(t, renameOld, 1)
	e.create(t)
	e.reconcile(t)

	waiting := e.wantJob(t, job.StateAwaitingApproval)

	if renamedAt == job.StateAwaitingApproval {
		e.rename(t)
	}

	e.approve(t, &waiting)
	e.wantJob(t, job.StateQueued)

	if renamedAt == job.StateQueued {
		e.rename(t)
	}

	if res := e.reconcile(t); res.Dispatched != 1 {
		t.Fatalf("Reconcile = %+v, want the approved job dispatched", res)
	}

	got := e.wantJob(t, job.StateDispatched)
	if len(got.Phases[1].Gates) != 1 || len(got.Phases[1].Approvals) != 1 {
		t.Fatalf("phase = %+v, want one gate and its approval", got.Phases[1])
	}
}

// TestRenamedStackKeepsItsOwnDefault proves that the approval default of the renamed
// stack counts, also when it is saved under the new name, and that the default of a new
// stack with the old name does not.
//
// Removal test: read the defaults by name in the gate store.
func TestRenamedStackKeepsItsOwnDefault(t *testing.T) {
	t.Parallel()

	onEachRenameStore(t, func(t *testing.T, e *renameEnv) {
		t.Helper()

		e.create(t)
		e.rename(t)
		seedStack(t, e.store, e.ns, renameOld, reuseID)
		e.needApprovals(t, renameOld, 5)
		e.needApprovals(t, renameNew, 2)

		if res := e.reconcile(t); res.Gated != 1 || res.Dispatched != 0 {
			t.Fatalf("Reconcile = %+v, want one job that waits for approval", res)
		}

		got := e.wantJob(t, job.StateAwaitingApproval)
		if g := got.Phases[1].Gates; len(g) != 1 || g[0].Approvals != 2 {
			t.Fatalf("gates = %+v, want the 2 approvals of the renamed stack", g)
		}
	})
}

// TestNewStackWithTheNameGetsNoJob proves that the job of a deleted stack ends, and
// that a new stack with its name does not get it.
//
// Removal test: find the unit of a queued job by its name.
func TestNewStackWithTheNameGetsNoJob(t *testing.T) {
	t.Parallel()

	onEachRenameStore(t, func(t *testing.T, e *renameEnv) {
		t.Helper()

		e.create(t)

		entry := nsChange(e.ns.CreatedAt, e.ns.Name, "pulumi:acme/"+renameOld)

		err := e.store.DeleteStack(t.Context(), e.ref(t, renameOld), e.ns.Fence(), stack.EmptyGuard(),
			inventory.Deletion{Entry: entry, PurgeAfter: e.ns.CreatedAt.Add(time.Hour)})
		if err != nil {
			t.Fatalf("delete the stack: %v", err)
		}

		seedStack(t, e.store, e.ns, renameOld, reuseID)

		if res := e.reconcile(t); res.Ended != 1 || res.Dispatched != 0 {
			t.Fatalf("Reconcile = %+v, want one job that ended", res)
		}

		if got := e.wantJob(t, job.StateFailed); got.Reason != job.ReasonUnitGone {
			t.Fatalf("reason = %q, want %q", got.Reason, job.ReasonUnitGone)
		}
	})
}
