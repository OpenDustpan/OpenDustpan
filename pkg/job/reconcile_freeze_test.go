package job_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// queuedStore is a job.Store with one queued job and no freeze rule: Apply
// accepts every change, so only the service guard of the reconcile can refuse
// a dispatch in a freeze.
type queuedStore struct {
	job.Store

	queued  job.Job
	applied atomic.Int32

	// entries holds the entries of the calls of Apply.
	entries []audit.Entry
	// denied holds the entries of the calls of DenyStart.
	denied []audit.Entry
	// denyErr fails DenyStart.
	denyErr error
	// held holds the entries of the calls of Hold.
	held []audit.Entry
	// holds are the waits of the calls of Hold.
	holds []job.WaitHold
	// holdErr fails Hold.
	holdErr error
}

// DenyStart implements job.StartDenier.
func (s *queuedStore) DenyStart(_ context.Context, _ namespace.Fence, e audit.Entry) error {
	if s.denyErr != nil {
		return s.denyErr
	}

	s.denied = append(s.denied, e)

	return nil
}

// checkDeniedCount fails the test unless the store holds want denial entries.
func checkDeniedCount(t *testing.T, s *queuedStore, want int) {
	t.Helper()

	if len(s.denied) != want {
		t.Fatalf("denial entries = %d, want %d", len(s.denied), want)
	}
}

// Orphans implements job.Store.
func (*queuedStore) Orphans(context.Context, int) ([]job.Orphan, []job.DamagedRow, error) {
	return nil, nil, nil
}

// List implements job.Store. Only the dispatch read, which has no time bound,
// returns the job.
func (s *queuedStore) List(_ context.Context, f job.Filter) (job.Page, error) {
	if !f.StateChangedBefore.IsZero() {
		return job.Page{Jobs: nil, Damaged: nil, After: ""}, nil
	}

	return job.Page{Jobs: []job.Job{s.queued}, Damaged: nil, After: ""}, nil
}

// Apply implements job.Store.
func (s *queuedStore) Apply(
	_ context.Context, _ job.Change, _ namespace.Fence, entries []audit.Entry,
) (job.Job, error) {
	s.applied.Add(1)
	s.entries = append(s.entries, entries...)

	return s.queued, nil
}

// acmeNamespaces is a job.NamespaceReader that knows the namespace acme.
type acmeNamespaces struct{}

// GetNamespace implements job.NamespaceReader.
func (acmeNamespaces) GetNamespace(_ context.Context, name namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{
		CreatedAt:           time.Time{},
		ID:                  "",
		Name:                name,
		PrimaryInstallation: "",
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
		FailoverVersion:     0,
	}, nil
}

// errFreezeRead is the error of a freeze read that fails.
var errFreezeRead = errors.New("freeze read failed")

// errFreezeReadBroken is a freeze read error that holds a line break, as the
// wrapped error of a driver can.
var errFreezeReadBroken = errors.New("freeze read failed\non the second line")

// listedFreezes is a job.FreezeStore that lists its freezes.
type listedFreezes struct {
	job.FreezeStore

	freezes []job.Freeze
	err     error
}

// ListFreezes implements job.FreezeStore.
func (l listedFreezes) ListFreezes(
	context.Context, namespace.Name, time.Time, job.FreezePage,
) ([]job.Freeze, error) {
	return l.freezes, l.err
}

// freezingStore is a queuedStore that is also a job.FreezeStore.
type freezingStore struct {
	*queuedStore
	listedFreezes
}

// reconcileResult returns the result of a run with the given counts. Every
// refusal of the freeze gate keeps the job queued, so no run of this test
// fails a job: Failed stays 0.
func reconcileResult(dispatched, waiting int) job.ReconcileResult {
	return job.ReconcileResult{
		Ended: 0, Expired: 0, Dispatched: dispatched, Gated: 0, Opened: 0, Replanned: 0, Waiting: waiting, Skipped: 0,
		Failed: 0,
	}
}

// laterFreezes returns n freezes of acme that start long after the time of
// the check. None of them is active, so each full page makes the gate read
// the next page until it stops at its bound.
func laterFreezes(n int) []job.Freeze {
	later := time.Date(2999, time.January, 1, 0, 0, 0, 0, time.UTC)
	out := make([]job.Freeze, n)

	for i := range out {
		out[i] = job.Freeze{
			ID: "frz-later-" + strconv.Itoa(i), Namespace: "acme", Reason: "later", StartsAt: later,
			EndsAt: time.Time{}, CreatedBy: "bo", EndedBy: "",
		}
	}

	return out
}

// TestReconcileDispatchWritesDenial checks that the reconcile writes one denial
// entry for a queued job that does not show the refusal yet. Every error of
// checkFreeze writes its entry with its reason: a missing freeze store, a
// failed freeze read, and too many freezes each refuse and record their reason.
// Layer: the reconcile. Remove the denyFrozen call of dispatch and this test
// fails.
func TestReconcileDispatchWritesDenial(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	active := &listedFreezes{FreezeStore: nil, freezes: []job.Freeze{{
		ID: "frz-1", Namespace: "acme", Reason: "release week", StartsAt: freezeTestNow().Add(-time.Hour),
		EndsAt: time.Time{}, CreatedBy: "bo", EndedBy: "",
	}}, err: nil}

	tests := []struct {
		name       string
		freezes    *listedFreezes
		breakGlass *job.BreakGlass
		want       job.ReconcileResult
		applied    int32
		denied     int
		wantReason string
	}{
		{"active freeze keeps the job queued", active, nil, reconcileResult(0, 1), 0, 1, "frz-1"},
		{"a store that is no freeze store fails closed", nil, nil, reconcileResult(0, 1), 0, 1, "no freeze store"},
		{
			"break-glass passes", active, &job.BreakGlass{Reason: "outage", Freeze: "frz-1"},
			reconcileResult(1, 0), 1, 0, "",
		},
		{
			"a failed freeze read fails closed",
			&listedFreezes{FreezeStore: nil, freezes: nil, err: errFreezeRead}, nil, reconcileResult(0, 1), 0, 1,
			"could not be read",
		},
		{
			"no freeze dispatches", &listedFreezes{FreezeStore: nil, freezes: nil, err: nil}, nil,
			reconcileResult(1, 0), 1, 0, "",
		},
		{
			"too many freezes fail closed",
			&listedFreezes{FreezeStore: nil, freezes: laterFreezes(job.MaxFreezePage), err: nil}, nil,
			reconcileResult(0, 1), 0, 1, "too many",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			reconcileDispatchDenial(t, unit, tt)
		})
	}
}

func reconcileDispatchDenial(t *testing.T, unit identity.Object, tt struct {
	name       string
	freezes    *listedFreezes
	breakGlass *job.BreakGlass
	want       job.ReconcileResult
	applied    int32
	denied     int
	wantReason string
},
) {
	t.Helper()

	queued := newFreezeJob(unit)
	queued.BreakGlass = tt.breakGlass
	store := &queuedStore{
		Store:   nil,
		queued:  *queued,
		applied: atomic.Int32{},
		entries: nil,
		denied:  nil,
		denyErr: nil,
		held:    nil,
		holds:   nil,
		holdErr: nil,
	}

	var jobs job.Store = store
	if tt.freezes != nil {
		jobs = freezingStore{queuedStore: store, listedFreezes: *tt.freezes}
	}

	cfg := job.ReconcilerConfig{
		Reviews: nil,
		Recheck: noDefaults,
		Store:   jobs, Namespaces: acmeNamespaces{}, Principal: reconcilePrincipalOf(t), Authorizer: allowAll{},
		QueueTimeout: 0, DispatchTimeout: 0, StateTimeout: 0,
		MaxPlanAge: 0, Approvers: gate.ApproverPolicy{Production: false, IsDev: nil}, Batch: 0, Now: nil,
		FreshGuard: freshstep.Guard{}, Log: nil,
		DecidePlan: nil,
	}

	r, err := job.NewReconciler(cfg)
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	res, err := r.Reconcile(t.Context())
	if err != nil || res != tt.want {
		t.Fatalf("Reconcile = %+v, %v; want %+v", res, err, tt.want)
	}

	if got := store.applied.Load(); got != tt.applied {
		t.Fatalf("Apply calls = %d, want %d", got, tt.applied)
	}

	checkDeniedCount(t, store, tt.denied)

	if tt.wantReason != "" {
		e := store.denied[0]
		if !strings.Contains(e.Reason, tt.wantReason) {
			t.Fatalf("denial reason = %q, want %q", e.Reason, tt.wantReason)
		}
	}
}

// TestReconcileRepeatsTheDenialOfAJobThatShowsNoFreeze checks that two passes over
// a refused job write two denial entries when the store cannot write the freeze
// into the job. The audit log is then the only record of the refusal.
func TestReconcileRepeatsTheDenialOfAJobThatShowsNoFreeze(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	queued := newFreezeJob(unit)
	store := &queuedStore{
		Store:   nil,
		queued:  *queued,
		applied: atomic.Int32{},
		entries: nil,
		denied:  nil,
		denyErr: nil,
		held:    nil,
		holds:   nil,
		holdErr: errHoldWrite,
	}
	freezes := listedFreezes{FreezeStore: nil, freezes: []job.Freeze{{
		ID: "frz-1", Namespace: "acme", Reason: "release week", StartsAt: freezeTestNow().Add(-time.Hour),
		EndsAt: time.Time{}, CreatedBy: "bo", EndedBy: "",
	}}, err: nil}

	cfg := job.ReconcilerConfig{
		Reviews: nil,
		Recheck: noDefaults,
		Store:   freezingStore{queuedStore: store, listedFreezes: freezes}, Namespaces: acmeNamespaces{},
		Principal: reconcilePrincipalOf(t), Authorizer: allowAll{},
		QueueTimeout: 0, DispatchTimeout: 0, StateTimeout: 0, MaxPlanAge: 0,
		Approvers: gate.ApproverPolicy{Production: false, IsDev: nil}, Batch: 0, Now: nil,
		FreshGuard: freshstep.Guard{}, Log: nil,
		DecidePlan: nil,
	}

	r, err := job.NewReconciler(cfg)
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	for range 2 {
		if _, err := r.Reconcile(t.Context()); err != nil {
			t.Fatalf("Reconcile = %v", err)
		}
	}

	checkDeniedCount(t, store, 2)
}

// Layer: the reconcile. Remove the denyFrozen call of dispatch and this test
// fails.
func TestReconcileFrozenDispatchWritesOneDenial(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	store := &queuedStore{
		Store:   nil,
		queued:  *newFreezeJob(unit),
		applied: atomic.Int32{},
		entries: nil,
		denied:  nil,
		denyErr: nil,
		held:    nil,
		holds:   nil,
		holdErr: nil,
	}
	freezes := listedFreezes{FreezeStore: nil, freezes: []job.Freeze{{
		ID: "frz-1", Namespace: "acme", Reason: "release week", StartsAt: freezeTestNow().Add(-time.Hour),
		EndsAt: time.Time{}, CreatedBy: "bo", EndedBy: "",
	}}, err: nil}

	r, err := job.NewReconciler(job.ReconcilerConfig{
		Reviews: nil,
		Recheck: noDefaults,
		Store:   freezingStore{queuedStore: store, listedFreezes: freezes}, Namespaces: acmeNamespaces{},
		Principal: reconcilePrincipalOf(t), Authorizer: allowAll{},
		QueueTimeout: 0, DispatchTimeout: 0, StateTimeout: 0, MaxPlanAge: 0,
		Approvers: gate.ApproverPolicy{Production: false, IsDev: nil}, Batch: 0, Now: nil,
		FreshGuard: freshstep.Guard{}, Log: nil,
		DecidePlan: nil,
	})
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	if _, err := r.Reconcile(t.Context()); err != nil {
		t.Fatalf("Reconcile = %v", err)
	}

	checkDeniedCount(t, store, 1)

	e := store.denied[0]
	if e.Outcome != audit.OutcomeDenied || e.Object != unit.String() || !strings.Contains(e.Reason, "frz-1") {
		t.Fatalf("denial entry = %+v, want a denied dispatch on the unit that names frz-1", e)
	}

	if err := e.Validate(); err != nil {
		t.Fatalf("denial entry does not validate: %v", err)
	}
}

// TestReconcileReadFailureWithALineBreakWritesAValidDenial checks that a read
// error with a line break still writes its denial entry: the reason of a
// refusal that is not ErrFrozen is fixed text, so the entry stays a valid
// audit reason and the store accepts it. Remove the fixed reason of denyFrozen
// and this test fails: the raw error holds a line break, the reason is not
// valid, and DenyStart refuses the entry.
func TestReconcileReadFailureWithALineBreakWritesAValidDenial(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	readErr := errFreezeReadBroken
	store := &queuedStore{
		Store:   nil,
		queued:  *newFreezeJob(unit),
		applied: atomic.Int32{},
		entries: nil,
		denied:  nil,
		denyErr: nil,
		held:    nil,
		holds:   nil,
		holdErr: nil,
	}

	r, err := job.NewReconciler(job.ReconcilerConfig{
		Reviews: nil,
		Recheck: noDefaults,
		Store: freezingStore{queuedStore: store, listedFreezes: listedFreezes{
			FreezeStore: nil, freezes: nil, err: readErr,
		}}, Namespaces: acmeNamespaces{},
		Principal: reconcilePrincipalOf(t), Authorizer: allowAll{},
		QueueTimeout: 0, DispatchTimeout: 0, StateTimeout: 0, MaxPlanAge: 0,
		Approvers: gate.ApproverPolicy{Production: false, IsDev: nil}, Batch: 0, Now: nil,
		FreshGuard: freshstep.Guard{}, Log: nil,
		DecidePlan: nil,
	})
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	res, err := r.Reconcile(t.Context())
	if err != nil || res != reconcileResult(0, 1) {
		t.Fatalf("Reconcile = %+v, %v; want %+v", res, err, reconcileResult(0, 1))
	}

	checkDeniedCount(t, store, 1)

	e := store.denied[0]
	if strings.ContainsAny(e.Reason, "\n\r") || strings.Contains(e.Reason, readErr.Error()) {
		t.Fatalf("denial reason = %q, want the fixed reason without the raw error", e.Reason)
	}

	if err := e.Validate(); err != nil {
		t.Fatalf("denial entry does not validate: %v", err)
	}
}

// freezingStoreNoDenier is a job.Store and a job.FreezeStore that records no
// denied start: it is no job.StartDenier, as a store written before the port.
type freezingStoreNoDenier struct {
	job.Store
	listedFreezes
}

// TestReconcileNeedsAStoreThatRecordsDenials checks that a store that records
// no denied start cannot run the reconcile: NewReconciler refuses it, so no
// refusal of a frozen dispatch and no refusal of the authorizer can happen
// without its denial entry. With a store that records denials, a run that the
// authorizer refuses (here an authorizer that cannot decide) changes no job and
// writes one denial entry.
func TestReconcileNeedsAStoreThatRecordsDenials(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	store := &queuedStore{
		Store:   nil,
		queued:  *newFreezeJob(unit),
		applied: atomic.Int32{},
		entries: nil,
		denied:  nil,
		denyErr: nil,
		held:    nil,
		holds:   nil,
		holdErr: nil,
	}
	freezes := listedFreezes{FreezeStore: nil, freezes: nil, err: nil}

	cfg := job.ReconcilerConfig{
		Reviews: nil,
		Recheck: noDefaults,
		Store:   freezingStoreNoDenier{Store: store, listedFreezes: freezes}, Namespaces: acmeNamespaces{},
		Principal: reconcilePrincipalOf(t), Authorizer: failingAuthorizer{},
		QueueTimeout: 0, DispatchTimeout: 0, StateTimeout: 0, MaxPlanAge: 0,
		Approvers: gate.ApproverPolicy{Production: false, IsDev: nil}, Batch: 0, Now: nil,
		FreshGuard: freshstep.Guard{}, Log: nil,
		DecidePlan: nil,
	}

	if _, refused := job.NewReconciler(cfg); !errors.Is(refused, job.ErrInvalid) {
		t.Fatalf("NewReconciler with a store that records no denial = %v, want ErrInvalid", refused)
	}

	cfg.Store = freezingStore{queuedStore: store, listedFreezes: freezes}

	r, err := job.NewReconciler(cfg)
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	if _, err := r.Reconcile(t.Context()); err != nil {
		t.Fatalf("Reconcile = %v", err)
	}

	if store.applied.Load() != 0 || len(store.denied) != 1 || store.denied[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("Apply calls = %d, denial entries = %+v, want no change and one denial",
			store.applied.Load(), store.denied)
	}
}

// TestFreezeGateRefusalEntryFailureKeepsRefusal checks that a failed fenced
// write of the denial entry keeps the dispatch refused: the job stays queued,
// Apply is not called, and the run counts the job as waiting and as failed.
// Layer: the reconcile. Remove the run.fail call of a failed DenyStart in
// denyFrozen and this test fails: the run counts no failure.
func TestFreezeGateRefusalEntryFailureKeepsRefusal(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	active := listedFreezes{FreezeStore: nil, freezes: []job.Freeze{{
		ID: "frz-1", Namespace: "acme", Reason: "release week", StartsAt: freezeTestNow().Add(-time.Hour),
		EndsAt: time.Time{}, CreatedBy: "bo", EndedBy: "",
	}}, err: nil}

	tests := []struct {
		name    string
		freezes listedFreezes
	}{
		{"active freeze", active},
		{"a failed freeze read", listedFreezes{FreezeStore: nil, freezes: nil, err: errFreezeRead}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			store := &queuedStore{
				Store:   nil,
				queued:  *newFreezeJob(unit),
				applied: atomic.Int32{},
				entries: nil,
				denied:  nil,
				denyErr: errDenyWrite,
				held:    nil,
				holds:   nil,
				holdErr: nil,
			}

			r, err := job.NewReconciler(job.ReconcilerConfig{
				Reviews: nil,
				Recheck: noDefaults,
				Store:   freezingStore{queuedStore: store, listedFreezes: tt.freezes}, Namespaces: acmeNamespaces{},
				Principal: reconcilePrincipalOf(t), Authorizer: allowAll{},
				QueueTimeout: 0, DispatchTimeout: 0, StateTimeout: 0, MaxPlanAge: 0,
				Approvers: gate.ApproverPolicy{Production: false, IsDev: nil}, Batch: 0, Now: nil,
				FreshGuard: freshstep.Guard{}, Log: nil,
				DecidePlan: nil,
			})
			if err != nil {
				t.Fatalf("NewReconciler = %v", err)
			}

			res, err := r.Reconcile(t.Context())
			if err != nil {
				t.Fatalf("Reconcile = %v", err)
			}

			want := job.ReconcileResult{
				Ended:      0,
				Expired:    0,
				Dispatched: 0,
				Gated:      0,
				Opened:     0,
				Replanned:  0,
				Waiting:    1,
				Skipped:    0,
				Failed:     1,
			}

			if res != want {
				t.Fatalf("Reconcile = %+v, want %+v", res, want)
			}

			if store.applied.Load() != 0 || len(store.denied) != 0 {
				t.Fatalf("Apply calls = %d, denial entries = %d, want none", store.applied.Load(), len(store.denied))
			}
		})
	}
}

// errFenceRead is the error of a namespace read that fails, so the fence of
// the denial entry cannot be read.
var errFenceRead = errors.New("the namespace is down")

// brokenNamespaces is a job.NamespaceReader whose read fails.
type brokenNamespaces struct{}

// GetNamespace implements job.NamespaceReader.
func (brokenNamespaces) GetNamespace(_ context.Context, _ namespace.Name) (namespace.Namespace, error) {
	return namespace.Namespace{
		CreatedAt: time.Time{}, ID: "", Name: "", PrimaryInstallation: "",
		Overrides: namespace.Overrides{Forced: false, Unlocked: false}, FailoverVersion: 0,
	}, errFenceRead
}

// TestReconcileFrozenDispatchWhenTheFenceFails checks the branch for a fence
// that the run cannot read: the denial is not written, the run skips the job,
// and the dispatch stays refused.
func TestReconcileFrozenDispatchWhenTheFenceFails(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatalf("unit object: %v", err)
	}

	store := &queuedStore{
		Store:   nil,
		queued:  *newFreezeJob(unit),
		applied: atomic.Int32{},
		entries: nil,
		denied:  nil,
		denyErr: nil,
		held:    nil,
		holds:   nil,
		holdErr: nil,
	}
	freezes := listedFreezes{FreezeStore: nil, freezes: []job.Freeze{{
		ID: "frz-1", Namespace: "acme", Reason: "release week", StartsAt: freezeTestNow().Add(-time.Hour),
		EndsAt: time.Time{}, CreatedBy: "bo", EndedBy: "",
	}}, err: nil}

	r, err := job.NewReconciler(job.ReconcilerConfig{
		Reviews: nil,
		Recheck: noDefaults,
		Store:   freezingStore{queuedStore: store, listedFreezes: freezes}, Namespaces: brokenNamespaces{},
		Principal: reconcilePrincipalOf(t), Authorizer: allowAll{},
		QueueTimeout: 0, DispatchTimeout: 0, StateTimeout: 0, MaxPlanAge: 0,
		Approvers: gate.ApproverPolicy{Production: false, IsDev: nil}, Batch: 0, Now: nil,
		FreshGuard: freshstep.Guard{}, Log: nil,
		DecidePlan: nil,
	})
	if err != nil {
		t.Fatalf("NewReconciler = %v", err)
	}

	res, err := r.Reconcile(t.Context())
	if err != nil {
		t.Fatalf("Reconcile = %v", err)
	}

	want := job.ReconcileResult{
		Ended: 0, Expired: 0, Dispatched: 0, Gated: 0, Opened: 0, Replanned: 0, Waiting: 1, Skipped: 1, Failed: 0,
	}

	if res != want {
		t.Fatalf("Reconcile = %+v, want %+v", res, want)
	}

	if store.applied.Load() != 0 || len(store.denied) != 0 {
		t.Fatalf("Apply calls = %d, denial entries = %d, want none", store.applied.Load(), len(store.denied))
	}
}
