package job_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errDispatchBroken = errors.New("the dispatch is broken")

// recordingDispatcher holds the jobs of the calls of DispatchQueued.
type recordingDispatcher struct {
	asked []job.ID
	// ended is the error of the context at the call.
	ended error
	// bounded reports whether the call had a deadline.
	bounded bool
	err     error
}

// DispatchQueued stands for Reconciler.DispatchQueued.
func (d *recordingDispatcher) DispatchQueued(ctx context.Context, id job.ID) error {
	d.asked = append(d.asked, id)
	d.ended = ctx.Err()
	_, d.bounded = ctx.Deadline()

	return d.err
}

// dispatchRig is approveRig with the dispatch d.
func dispatchRig(t *testing.T, d func(context.Context, job.ID) error, opts ...rigOption) *rig {
	t.Helper()

	return newRig(t, append(opts, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Approvers, cfg.DispatchQueued = openPolicy(), d

		for _, action := range []identity.Action{job.ActionJobRead, job.ActionJobApprove, job.ActionJobCancel} {
			r.authz.allow[string(action)+" "+r.unit.String()] = true
		}
	})...)
}

// endingStore is a svcStore that calls end after each change that it stored.
type endingStore struct {
	*svcStore

	end func()
}

// Apply implements job.Store.
func (s endingStore) Apply(
	ctx context.Context, c job.Change, f namespace.Fence, e []audit.Entry,
) (job.Job, error) {
	defer s.end()

	return s.svcStore.Apply(ctx, c, f, e)
}

// TestApprovalDispatchesTheJob proves that the approval that opens the last gate
// asks for the dispatch of the job, and that no other verdict does.
func TestApprovalDispatchesTheJob(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		before  []job.Approval
		verdict job.Verdict
		want    []job.ID
	}{
		{"the last approval", []job.Approval{approvedBy("bob")}, job.VerdictApprove, []job.ID{approveID}},
		{"one approval of two", nil, job.VerdictApprove, nil},
		{"a rejection", []job.Approval{approvedBy("bob")}, job.VerdictReject, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			d := new(recordingDispatcher)
			r := dispatchRig(t, d.DispatchQueued)
			r.seed(func(j *job.Job) { j.Phases[1].Approvals = tt.before })

			_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, tt.verdict, r.binding(), "no")
			if err != nil {
				t.Fatalf("Approve = %v", err)
			}

			if !slices.Equal(d.asked, tt.want) {
				t.Fatalf("dispatches = %v, want %v", d.asked, tt.want)
			}

			if len(tt.want) > 0 && !d.bounded {
				t.Fatal("the dispatch has no time limit")
			}
		})
	}
}

// TestApprovalStandsWhenTheDispatchFails proves that a failed dispatch does not
// fail the stored approval, and that a service with no dispatch approves.
func TestApprovalStandsWhenTheDispatchFails(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		d    func(context.Context, job.ID) error
	}{
		{"a failed dispatch", func(context.Context, job.ID) error { return errDispatchBroken }},
		{"no dispatch", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			r := dispatchRig(t, tt.d)
			r.seed(func(j *job.Job) { j.Phases[1].Approvals = []job.Approval{approvedBy("bob")} })

			_, err := r.svc.Approve(t.Context(), actorOf("carol"), approveID, job.VerdictApprove, r.binding(), "")
			if err != nil || len(r.store.applies) != 1 {
				t.Fatalf("Approve = %v with %d changes, want one stored approval", err, len(r.store.applies))
			}
		})
	}
}

// TestDispatchOutlivesTheRequest proves that the end of the request after the
// approval is stored does not stop the dispatch.
func TestDispatchOutlivesTheRequest(t *testing.T) {
	t.Parallel()

	d := new(recordingDispatcher)
	ctx, cancel := context.WithCancel(t.Context())
	r := dispatchRig(t, d.DispatchQueued, func(cfg *job.ServiceConfig, r *rig) {
		cfg.Store = endingStore{svcStore: r.store, end: cancel}
	})
	r.seed(func(j *job.Job) { j.Phases[1].Approvals = []job.Approval{approvedBy("bob")} })

	if _, err := r.svc.Approve(ctx, actorOf("carol"), approveID, job.VerdictApprove, r.binding(), ""); err != nil {
		t.Fatalf("Approve = %v", err)
	}

	if ctx.Err() == nil || len(d.asked) != 1 || d.ended != nil {
		t.Fatalf("dispatches = %v with the context error %v, want one that goes on", d.asked, d.ended)
	}
}

// Get implements job.Store. It knows the queued job only.
func (s *queuedStore) Get(_ context.Context, id job.ID) (job.Job, error) {
	if id != s.queued.ID {
		return job.Job{}, job.ErrNotFound
	}

	return s.queued, nil
}

// releaseFreezes returns a freeze of acme that is active at freezeTestNow.
func releaseFreezes() []job.Freeze {
	return []job.Freeze{{
		ID: "frz-1", Namespace: "acme", Reason: "release week", StartsAt: freezeTestNow().Add(-time.Hour),
		EndsAt: time.Time{}, CreatedBy: "bo", EndedBy: "",
	}}
}

// dispatchReconciler returns a Reconciler over s with recheck and the freezes.
func dispatchReconciler(
	t *testing.T, s *queuedStore, recheck func(context.Context, *job.Job) (job.Decision, error), freezes []job.Freeze,
) *job.Reconciler {
	t.Helper()

	store := defaultsFixture(s)
	store.freezes = freezes

	r, err := job.NewReconciler(reconcilerConfig(func(c *job.ReconcilerConfig) {
		c.Store, c.Namespaces, c.Recheck, c.Now = store, acmeNamespaces{}, recheck, freezeTestNow
	}))
	if err != nil {
		t.Fatal(err)
	}

	return r
}

// TestDispatchQueuedKeepsTheChecks proves that the dispatch of one job makes the
// checks of a reconcile run, and that it leaves a job alone that is not queued.
func TestDispatchQueuedKeepsTheChecks(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "network")
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name    string
		state   job.State
		missing bool
		recheck func(context.Context, *job.Job) (job.Decision, error)
		freezes []job.Freeze
		applied int32
		denied  int
		held    int
	}{
		{"a queued job", job.StateQueued, false, noDefaults, nil, 1, 0, 0},
		{"a job that runs", job.StateRunning, false, noDefaults, nil, 0, 0, 0},
		{"a job that waits for approval", job.StateAwaitingApproval, false, noDefaults, nil, 0, 0, 0},
		{"a job that ended", job.StateSucceeded, false, noDefaults, nil, 0, 0, 0},
		{"a job that is not there", job.StateQueued, true, noDefaults, nil, 0, 0, 0},
		{"a freeze", job.StateQueued, false, noDefaults, releaseFreezes(), 0, 1, 0},
		{"no recheck", job.StateQueued, false, nil, nil, 0, 0, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := new(queuedStore)
			s.queued = *newFreezeJob(unit.WithUnitID("unt-abc"))
			s.queued.State = tt.state

			id := s.queued.ID
			if tt.missing {
				id = "job-other"
			}

			err := dispatchReconciler(t, s, tt.recheck, tt.freezes).DispatchQueued(t.Context(), id)
			if errors.Is(err, job.ErrNotFound) != tt.missing || (err != nil && !tt.missing) {
				t.Fatalf("DispatchQueued = %v, want ErrNotFound %v", err, tt.missing)
			}

			if s.applied.Load() != tt.applied || len(s.denied) != tt.denied || len(s.held) != tt.held {
				t.Fatalf("changes %d, denials %d, holds %d; want %d, %d, %d",
					s.applied.Load(), len(s.denied), len(s.held), tt.applied, tt.denied, tt.held)
			}
		})
	}
}
