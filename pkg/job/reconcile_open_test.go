package job_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// waitingStore is a job.Store that holds one waiting job and records each
// change. It checks nothing, so the reconcile alone must refuse.
type waitingStore struct {
	job.Store

	waiting job.Job
	changes []job.Change
	entries []audit.Entry
}

// DenyStart implements job.StartDenier.
func (*waitingStore) DenyStart(context.Context, namespace.Fence, audit.Entry) error { return nil }

// Orphans implements job.Store.
func (*waitingStore) Orphans(context.Context, int) ([]job.Orphan, []job.DamagedRow, error) {
	return nil, nil, nil
}

// List implements job.Store.
func (s *waitingStore) List(_ context.Context, f job.Filter) (job.Page, error) {
	if !slices.Contains(f.States, s.waiting.State) {
		return job.Page{Jobs: nil, Damaged: nil, After: ""}, nil
	}

	return job.Page{Jobs: []job.Job{s.waiting}, Damaged: nil, After: ""}, nil
}

// Apply implements job.Store.
func (s *waitingStore) Apply(
	_ context.Context, c job.Change, _ namespace.Fence, entries []audit.Entry,
) (job.Job, error) {
	s.changes, s.entries = append(s.changes, c), append(s.entries, entries...)

	return s.waiting, nil
}

// TestReconcileOpensOnlyOpenGates removes the store checks and proves that the
// reconcile opens a waiting job only when counted approvals meet its gates.
func TestReconcileOpensOnlyOpenGates(t *testing.T) {
	t.Parallel()

	production := gate.ApproverPolicy{Production: true, IsDev: func(s string) bool { return s == "bo" }}
	reject := func(j *job.Job) {
		no := matchApproval("cy", "a")
		no.Verdict = job.VerdictReject
		j.Phases[0].Approvals = append(j.Phases[0].Approvals, no)
	}

	for _, tc := range []struct {
		name   string
		policy gate.ApproverPolicy
		edit   func(j *job.Job)
		opened int
		failed int
	}{
		{"approved", devInstallation, func(*job.Job) {}, 1, 0},
		{"no approval", devInstallation, func(j *job.Job) { j.Phases[0].Approvals = nil }, 0, 0},
		{"rejected", devInstallation, reject, 0, 0},
		{"dev subject on a production installation", production, func(*job.Job) {}, 0, 0},
		{"no gate", devInstallation, func(j *job.Job) { j.Phases[0].Gates = nil }, 0, 0},
		{"no phase left", devInstallation, func(j *job.Job) { j.Current = len(j.Phases) }, 0, 1},
		{"negative phase", devInstallation, func(j *job.Job) { j.Current = -1 }, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := waitingFixture(t)
			tc.edit(&store.waiting)

			res := reconcileWaiting(t, store, tc.policy)
			if res.Opened != tc.opened || res.Failed != tc.failed || len(store.changes) != tc.opened {
				t.Fatalf("reconcile = %+v with %d changes, want %d opened and %d failed", res, len(store.changes),
					tc.opened, tc.failed)
			}

			if tc.opened == 1 {
				checkOpenEntry(t, store)
			}
		})
	}
}

// waitingFixture returns a store with a refresh that waits behind one gate,
// which the approval of bo meets.
func waitingFixture(t *testing.T) *waitingStore {
	t.Helper()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	j := newFreezeJob(unit)
	j.State = job.StateAwaitingApproval
	j.Phases[0].Gates = []job.Gate{matchGate("a", 1, false)}
	j.Phases[0].Approvals = []job.Approval{matchApproval("bo", "a")}

	return &waitingStore{Store: nil, waiting: *j, changes: nil, entries: nil}
}

func reconcileWaiting(t *testing.T, store job.Store, policy gate.ApproverPolicy) job.ReconcileResult {
	t.Helper()

	r, err := job.NewReconciler(job.ReconcilerConfig{
		Reviews: nil, DecidePlan: nil,
		Recheck: noDefaults, Store: store, Namespaces: acmeNamespaces{}, Principal: reconcilePrincipalOf(t),
		Authorizer: allowAll{}, QueueTimeout: 0, DispatchTimeout: 0, StateTimeout: 0, MaxPlanAge: 0,
		Approvers: policy, Batch: 0, Now: time.Now, FreshGuard: freshOff(t), Log: nil,
	})
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	res, err := r.Reconcile(t.Context())
	if err != nil {
		t.Fatalf("Reconcile = %v", err)
	}

	return res
}

// checkOpenEntry checks the change and the audit entry of an opened job.
func checkOpenEntry(t *testing.T, store *waitingStore) {
	t.Helper()

	if c := store.changes[0]; c.Event != job.EventApproved || c.Approval != nil {
		t.Fatalf("change = %+v, want the event approved with no approval", c)
	}

	if len(store.entries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(store.entries))
	}

	const reason = "job.reconcile: the recorded approvals meet every requirement of phase apply under the current settings"

	e := store.entries[0]
	if e.Subject != "housekeeping:job-reconcile" || e.Outcome != audit.OutcomeSuccess || e.Reason != reason ||
		e.Action != string(job.ActionUnitRunApply) || e.JobID != string(store.waiting.ID) {
		t.Fatalf("audit entry = %+v, want the reconcile, the start action and the reason", e)
	}
}
