package dustpan

import (
	"errors"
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

// renameTime is the time of the clock of the server in these tests.
func renameTime() time.Time { return time.UnixMilli(1_790_000_000_000).UTC() }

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
	cfg.now = renameTime

	ns := createCollectionNamespace(t, st, renameTime())

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: cfg.now, Installation: "eu-west"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	gates, err := newStateWriteGates(cfg, namespaces, cfg.authorizer)
	if err != nil {
		t.Fatalf("gate service: %v", err)
	}

	var svc services

	svc.namespaces, svc.stateWrite = namespaces, gates

	return &renameEnv{store: st, cfg: cfg, svc: svc, ns: ns, unit: seedStack(t, st, ns, renameOld, renameID)}
}

// create stores a queued apply job of the stack, with a stored plan that the gates
// allowed.
func (e *renameEnv) create(t *testing.T) job.Job {
	t.Helper()

	var (
		logRef job.LogRef
		phase  job.Phase
	)

	phase.Kind = job.PhaseApply

	made := renameTime()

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

	var allowed job.PlanDecision

	allowed.Record, allowed.Result = gate.NewRecordID(), gate.ResultAllow
	allowed.Plan, allowed.At = j.Phases[0].Plan.Binding(), made
	j.Phases[1].Decision = &allowed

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

// remove deletes the stack name.
func (e *renameEnv) remove(t *testing.T, name string) {
	t.Helper()

	entry := nsChange(e.ns.CreatedAt, e.ns.Name, "pulumi:acme/"+name)

	err := e.store.DeleteStack(t.Context(), e.ref(t, name), e.ns.Fence(), stack.EmptyGuard(),
		inventory.Deletion{Entry: entry, PurgeAfter: e.ns.CreatedAt.Add(time.Hour)})
	if err != nil {
		t.Fatalf("delete the stack %s: %v", name, err)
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
		Credential: identity.CredentialSession, MachineID: "",
		Gate: job.GateApproval, For: []string{j.Phases[1].Gates[0].Name}, Subject: "bo", Agent: "",
		Verdict: job.VerdictApprove, Comment: "ok", Plan: &binding, At: renameTime(), Auth: "", AuthAt: time.Time{},
	}

	entries := []audit.Entry{nsChange(e.ns.CreatedAt, e.ns.Name, "approve")}
	if _, err := e.cfg.jobStore.Apply(t.Context(), c, e.ns.Fence(), entries); err != nil {
		t.Fatalf("approve: %v", err)
	}
}

// serverWithAllParts is the claim guard of the server on a server that has each part that
// a job needs to change resources. The gates stay the gates of the server.
type serverWithAllParts struct{ job.GateGuard }

// MissingParts implements job.GateGuard.
func (serverWithAllParts) MissingParts() error { return nil }

// claim polls once for the job pool, with the claim guard of the server. The job of
// these tests changes resources, and the server refuses such a job while a part is
// missing, so the guard says that no part is missing.
func (e *renameEnv) claim(t *testing.T) job.Assignment {
	t.Helper()

	guard, err := claimGates(e.cfg, e.svc.stateWrite)
	if err != nil {
		t.Fatalf("claim gates: %v", err)
	}

	a, err := e.cfg.jobClaimer(serverWithAllParts{guard}).Claim(t.Context(), job.ClaimRequest{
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

	createPrincipals(t, e.store, e.ns.CreatedAt, "bo")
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

// reference returns the reference of a stack by its name alone, as a tool adapter
// makes it.
func (e *renameEnv) reference(t *testing.T, name string) identity.Object {
	t.Helper()

	u, err := identity.UnitObject("pulumi", e.ns.Name, name)
	if err != nil {
		t.Fatalf("unit reference %s: %v", name, err)
	}

	return u
}

// limit saves an access limit of the namespace that forbids the approval of a job of
// the stack name.
func (e *renameEnv) limit(t *testing.T, name string) {
	t.Helper()

	store, ok := e.cfg.namespaceStore.(gate.Store)
	if !ok {
		t.Fatal("the store keeps no gates")
	}

	l := gate.AccessLimit{
		Scope: gate.NamespaceScope(e.ns.Name), ID: "one-stack", Version: 0,
		Policy: `forbid (principal, action == OpenDustpan::Action::"job:approve", resource == OpenDustpan::Object::"` +
			e.reference(t, name).String() + `");`,
	}

	entry := nsChange(e.ns.CreatedAt, e.ns.Name, "access-limit")
	if _, err := store.AccessLimits().Put(t.Context(), l, 0, e.ns.Fence(), entry); err != nil {
		t.Fatalf("save the access limit: %v", err)
	}
}

// TestLimitFollowsTheRenamedStack proves that an access limit on the new name of a
// stack stops an action on its job, which keeps the old name, and that a limit on the
// old name stops it only for the new stack with that name.
//
// Removal test: ask the engine with the object of the call in askLimits.
func TestLimitFollowsTheRenamedStack(t *testing.T) {
	t.Parallel()

	for _, limited := range []string{renameNew, renameOld} {
		t.Run("limit on "+limited, func(t *testing.T) {
			t.Parallel()

			onEachRenameStore(t, func(t *testing.T, e *renameEnv) {
				t.Helper()

				j := e.create(t)
				e.rename(t)
				other := seedStack(t, e.store, e.ns, renameOld, reuseID)
				e.limit(t, limited)

				var p identity.Principal

				p.Subject = "bo"

				authorizer := gate.LimitedAuthorizer(allowAllAuthorizer{}, e.svc.stateWrite.svc)
				for unit, want := range map[identity.Object]bool{
					j.Spec.Unit: limited == renameNew, other: limited == renameOld,
				} {
					err := authorizer.Authorize(t.Context(), p, job.ActionJobApprove, unit)
					if errors.Is(err, gate.ErrLimited) != want || (err != nil) != want {
						t.Fatalf(
							"Authorize on %s with the ID %s = %v, want limited = %v",
							unit,
							unit.UnitID(),
							err,
							want,
						)
					}
				}
			})
		})
	}
}

// TestLimitFollowsTheDeletedStack proves that an access limit on the new name of a
// stack still stops an action on its job after the stack is deleted, and that the
// decision record holds the new name.
//
// Removal test: use the name of the reference in deletedEntry, or the object of the
// call in noteLimitRefusal.
func TestLimitFollowsTheDeletedStack(t *testing.T) {
	t.Parallel()

	onEachRenameStore(t, func(t *testing.T, e *renameEnv) {
		t.Helper()

		j := e.create(t)
		e.rename(t)
		e.limit(t, renameNew)
		e.remove(t, renameNew)

		var p identity.Principal

		p.Subject = "bo"

		authorizer := gate.LimitedAuthorizer(allowAllAuthorizer{}, e.svc.stateWrite.svc)

		var refused *gate.RefusalError

		err := authorizer.Authorize(t.Context(), p, job.ActionJobApprove, j.Spec.Unit)
		if !errors.Is(err, gate.ErrLimited) || !errors.As(err, &refused) {
			t.Fatalf("Authorize on the deleted stack = %v, want the limit", err)
		}

		store, ok := e.cfg.namespaceStore.(gate.Store)
		if !ok {
			t.Fatal("the store keeps no gates")
		}

		rec, err := store.Records().Get(t.Context(), e.ns.Name, refused.Record)
		if err != nil {
			t.Fatalf("read the decision record: %v", err)
		}

		want := e.reference(t, renameNew).String()
		if len(rec.Units) != 1 || rec.Units[0].Unit.String() != want {
			t.Fatalf("the record has %d units, want one unit %s", len(rec.Units), want)
		}
	})
}

// approveByService approves the waiting job as the person bo, through the job service
// of the server.
func (e *renameEnv) approveByService(t *testing.T, j *job.Job) error {
	t.Helper()

	e.svc.gates = e.svc.stateWrite.svc

	starter, err := newJobService(e.svc, e.cfg)
	if err != nil || starter == nil {
		t.Fatalf("newJobService = %v, %v, want a service", starter, err)
	}

	var a job.Actor

	a.Principal.Subject = "bo"
	a.Principal.Kind, a.Principal.Credential = identity.KindPerson, identity.CredentialSession

	_, err = starter.Approve(t.Context(), a, j.ID, job.VerdictApprove, j.Phases[0].Plan.Binding(), "ok")

	return err
}

// TestApproveOfARenamedStack proves, through the job service, that the approval of a
// person dispatches the job of a renamed stack at once, and that an access limit on its
// new name stops the approval and keeps the job. A runner gets the job with the stable
// ID of the stack.
//
// Removal test: ask the engine with the object of the call in askLimits, or compare the
// name of the inventory entry in queuedMembership.
func TestApproveOfARenamedStack(t *testing.T) {
	t.Parallel()

	for _, limited := range []string{"", renameNew} {
		t.Run("limit on "+limited, func(t *testing.T) {
			t.Parallel()

			onEachRenameStore(t, func(t *testing.T, e *renameEnv) {
				t.Helper()

				createPrincipals(t, e.store, e.ns.CreatedAt, "bo")
				e.needApprovals(t, renameOld, 1)
				e.create(t)
				e.reconcile(t)
				e.rename(t)

				want := job.StateDispatched

				if limited != "" {
					want = job.StateAwaitingApproval

					e.limit(t, limited)
				}

				waiting := e.wantJob(t, job.StateAwaitingApproval)

				err := e.approveByService(t, &waiting)
				if errors.Is(err, identity.ErrDenied) != (limited != "") || (err != nil) != (limited != "") {
					t.Fatalf("Approve with the limit on %q = %v", limited, err)
				}

				e.wantJob(t, want)

				if limited == "" {
					e.wantClaimAfterApproval(t)
				}
			})
		})
	}
}

// wantClaimAfterApproval checks that the dispatched job shows no reason of the approval
// wait that ended, and that a runner gets it with the stable ID of the renamed stack.
func (e *renameEnv) wantClaimAfterApproval(t *testing.T) {
	t.Helper()

	if got := e.wantJob(t, job.StateDispatched); got.Reason != "" {
		t.Fatalf("reason of the dispatched job = %q, want none", got.Reason)
	}

	if a := e.claim(t); a.Job.ID != artifactRouteJob || a.Job.Spec.Unit.UnitID() != renameID {
		t.Fatalf("claim = job %s of unit %q, want the job of %q", a.Job.ID, a.Job.Spec.Unit.UnitID(), renameID)
	}
}

// TestJobWritesItsRenamedStackOnly proves that the job model of a state write goes
// by the stable ID: the job writes its stack under the new name, and not a new stack
// with the old name, and not a stack that does not exist.
//
// Removal test: compare the names in jobTokenWrite, or allow an unknown unit there.
func TestJobWritesItsRenamedStackOnly(t *testing.T) {
	t.Parallel()

	onEachRenameStore(t, func(t *testing.T, e *renameEnv) {
		t.Helper()

		e.create(t)
		e.rename(t)
		seedStack(t, e.store, e.ns, renameOld, reuseID)
		e.reconcile(t)

		var w gate.StateWrite

		w.Principal.Subject, w.Principal.JobID = "al", string(e.claim(t).Job.ID)
		w.Principal.Credential = identity.CredentialJobToken
		w.Operation, w.Action = gate.OperationApply, identity.ActionUnitWrite

		for name, denied := range map[string]bool{renameNew: false, renameOld: true, "web/none": true} {
			w.Unit = e.reference(t, name)

			err := e.svc.stateWrite.svc.GuardJobWrite(t.Context(), w)
			if errors.Is(err, identity.ErrDenied) != denied || (err != nil) != denied {
				t.Fatalf("GuardJobWrite on %s = %v, want denied = %v", name, err, denied)
			}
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

		e.remove(t, renameOld)

		seedStack(t, e.store, e.ns, renameOld, reuseID)

		if res := e.reconcile(t); res.Ended != 1 || res.Dispatched != 0 {
			t.Fatalf("Reconcile = %+v, want one job that ended", res)
		}

		if got := e.wantJob(t, job.StateFailed); got.Reason != job.ReasonUnitGone {
			t.Fatalf("reason = %q, want %q", got.Reason, job.ReasonUnitGone)
		}
	})
}
