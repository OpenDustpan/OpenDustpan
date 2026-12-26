package jobtest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

// errJobRead is the error of the first job read of a claimer over
// failFirstGet.
var errJobRead = errors.New("job read failed")

// failFirstGet is a job.Store whose first Get returns errJobRead. A claimer
// over it cannot run the operation that it claimed, so it gives the claim
// back.
type failFirstGet struct {
	job.Store

	once sync.Once
}

// Get implements job.Store.
func (s *failFirstGet) Get(ctx context.Context, id job.ID) (job.Job, error) {
	failed := false

	s.once.Do(func() { failed = true })

	if failed {
		return job.Job{}, errJobRead
	}

	return s.Store.Get(ctx, id)
}

// hookEnds is a durable.Store that runs hook once, before the first Release
// or GiveBack. The hook stands for a cancel that arrives after every read of
// the claimer and before its give-back writes.
type hookEnds struct {
	durable.Store

	once sync.Once
	hook func()
}

// Release implements durable.Store.
func (s *hookEnds) Release(ctx context.Context, c durable.Claim) error {
	s.once.Do(s.hook)

	return s.Store.Release(ctx, c)
}

// GiveBack implements durable.Store.
func (s *hookEnds) GiveBack(ctx context.Context, c durable.Claim) error {
	s.once.Do(s.hook)

	return s.Store.GiveBack(ctx, c)
}

// testGiveBackCancelBetween checks that a cancel that arrives just before the
// give-back of a claim leaves the operation running with its cancel, so that
// the claim after the expiry ends the operation and the job canceled. A
// give-back that ended the operation canceled would leave the job canceling
// with no operation to end it.
func testGiveBackCancelBetween(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	j := dispatched(t, h, f, plannedJob{unit: "", op: job.OperationPlan, steps: nil})
	a := claim(t, h, runnerOne, longRenew, runnerKind(&j))

	// The claim of runner-1 expires with the job running, so the next claim is a
	// takeover that reads a running job.
	lapse(t, h, &a)

	holder := job.NewClaimer(
		&failFirstGet{Store: h.Jobs, once: sync.Once{}},
		&hookEnds{Store: h.Durable, once: sync.Once{}, hook: func() { cancelJob(t, h, f, j.ID) }},
		h.Namespaces,
		NoGates{},
	)

	_, err := holder.Claim(t.Context(), request(runnerTwo, shortLease, runnerKind(&j)))
	if !errors.Is(err, errJobRead) {
		t.Fatalf("Claim with a failed job read = %v, want the read error", err)
	}

	op := opState(t, h, a.Claim)
	if op.State != durable.StateRunning || !op.CancelRequested || op.Claim.Owner != runnerTwo {
		t.Fatalf("operation after a give-back across a cancel = %s, cancel %v, owner %q; want running with the "+
			"cancel and the claim of runner-2", op.State, op.CancelRequested, op.Claim.Owner)
	}

	assertState(t, h, j.ID, job.StateCanceling)

	pause(t, time.Until(op.Claim.ExpiresAt)+lapses*pollEvery)

	noWork(t, h, runnerThree, runnerKind(&j), "after the claim that ends the canceled job")
	assertState(t, h, j.ID, job.StateCanceled)

	if op := opState(t, h, a.Claim); op.State != durable.StateCanceled {
		t.Fatalf("operation after the claim that ends the job = %s, want canceled", op.State)
	}
}

// unreadJob is a job.Store that cannot read the job id.
type unreadJob struct {
	job.Store

	id job.ID
}

// Get implements job.Store.
func (s unreadJob) Get(ctx context.Context, id job.ID) (job.Job, error) {
	if id == s.id {
		return job.Job{}, errJobRead
	}

	return s.Store.Get(ctx, id)
}

// testUnreadJobHoldsNoOther checks that a job that the claimer cannot read does
// not stop the jobs behind it, and that the poll gives its operation back, so
// that a claimer that can read the job takes it. A poll with nothing else to
// claim returns the read error and not ErrNoWork.
func testUnreadJobHoldsNoOther(t *testing.T, h Harness) {
	t.Helper()

	f := setUp(t, h)
	first := dispatched(t, h, f, plannedJob{unit: unitName(0), op: job.OperationPlan, steps: nil})
	second := dispatched(t, h, f, plannedJob{unit: unitName(1), op: job.OperationPlan, steps: nil})
	broken := job.NewClaimer(unreadJob{Store: h.Jobs, id: first.ID}, h.Durable, h.Namespaces, NoGates{})
	req := request(runnerOne, time.Minute, runnerKind(&first))

	a, err := broken.Claim(t.Context(), req)
	if err != nil || a.Job.ID != second.ID {
		t.Fatalf("Claim past a job that it cannot read = job %q, %v; want job %q", a.Job.ID, err, second.ID)
	}

	if _, err = broken.Claim(t.Context(), req); !errors.Is(err, errJobRead) || errors.Is(err, durable.ErrNoWork) {
		t.Fatalf("Claim with only a job that it cannot read = %v, want the read error", err)
	}

	assertState(t, h, first.ID, job.StateDispatched)

	if a = claim(t, h, runnerTwo, time.Minute, runnerKind(&first)); a.Job.ID != first.ID {
		t.Fatalf("Claim after the give-back = job %q, want job %q", a.Job.ID, first.ID)
	}
}
