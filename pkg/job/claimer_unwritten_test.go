package job_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/claimdenial"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errUnwritten = errors.New("the write failed")

// unwrittenOps is a queue of two operations with a Fail that does not work.
type unwrittenOps struct{ *heldOps }

// Fail implements durable.Store.
func (unwrittenOps) Fail(context.Context, durable.Claim, durable.Failure) error { return errUnwritten }

// unwrittenJobs is a job.Store that reads each job of the queue and fails each
// write with err.
type unwrittenJobs struct {
	job.Store

	j   job.Job
	err error
}

// Get implements job.Store.
func (s *unwrittenJobs) Get(_ context.Context, id job.ID) (job.Job, error) {
	j := s.j
	j.ID = id
	j.Phases = slices.Clone(j.Phases)
	j.Phases[0].Operation = map[job.ID]string{"job-1": "op-1", "job-2": "op-2"}[id]

	return j, nil
}

// Apply implements job.Store.
func (s *unwrittenJobs) Apply(
	context.Context, job.Change, namespace.Fence, []audit.Entry,
) (job.Job, error) {
	return job.Job{}, s.err
}

// enforcedGates is a job.GateGuard with one enforced gate.
type enforcedGates struct{}

// Enforced implements job.GateGuard.
func (enforcedGates) Enforced(context.Context, identity.Object) ([]job.EnforcedGate, error) {
	return make([]job.EnforcedGate, 1), nil
}

// MissingParts implements job.GateGuard.
func (enforcedGates) MissingParts() error { return nil }

// noGates is a job.GateGuard with no gate.
type noGates struct{}

// Enforced implements job.GateGuard.
func (noGates) Enforced(context.Context, identity.Object) ([]job.EnforcedGate, error) {
	return nil, nil
}

// MissingParts implements job.GateGuard.
func (noGates) MissingParts() error { return nil }

// TestPollGoesOnAfterAFailedWrite proves that a claim that the server cannot
// write does not end the poll: the poll tries the next operation, gives both
// back, and writes an entry for each.
//
// Removal test: return the error with no hold in assign, applyClaim, endPhase or
// endOperation.
func TestPollGoesOnAfterAFailedWrite(t *testing.T) {
	t.Parallel()

	unit, held := claimerUnit(t)

	for name, tc := range map[string]struct {
		state job.State
		err   error
		gates job.GateGuard
	}{
		"the claim":                   {job.StateDispatched, errUnwritten, noGates{}},
		"the claim, after each retry": {job.StateDispatched, job.ErrConflict, noGates{}},
		"the end of a refused phase":  {job.StateDispatched, errUnwritten, enforcedGates{}},
		"the end of an old operation": {job.StateSucceeded, errUnwritten, noGates{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			j := claimerJob(unit, held.ID)
			j.State = tc.state

			ops := newHeldOps(2)
			ctr := claimdenial.New(claimerClock)
			c := job.NewClaimer(&unwrittenJobs{Store: nil, j: j, err: tc.err}, unwrittenOps{ops},
				failingNamespaces{ns: held, err: nil}, tc.gates,
				job.WithClaimerClock(claimerClock), job.WithGiveBackAudit(ops, ctr.Count, ctr.Drain))

			if err := pollOnce(t, c); !errors.Is(err, tc.err) {
				t.Fatalf("Claim = %v, want %v", err, tc.err)
			}

			want := []string{"back op-1", "back op-2", "audit job-1", "audit job-2"}
			if !slices.Equal(ops.events, want) {
				t.Fatalf("calls = %q, want %q", ops.events, want)
			}

			if r := ops.reasons[0]; r != "claim given back after an error: job-unwritten, 1 in the window" {
				t.Fatalf("reason = %q, want one that names the failed write", r)
			}
		})
	}
}

// slowJobs is a job.Store whose Get fails after delay.
type slowJobs struct {
	job.Store

	delay time.Duration
}

// Get implements job.Store.
func (s slowJobs) Get(context.Context, job.ID) (job.Job, error) {
	<-time.NewTimer(s.delay).C

	return job.Job{}, errGiveBackJobRead
}

// TestSlowPollHoldsFewClaims proves that a poll with a slow store stops after
// 5 seconds, and gives its operations back: the other servers can run them.
//
// Removal test: remove the check of holdLimit from claimRunnable.
func TestSlowPollHoldsFewClaims(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ops := newHeldOps(64)
		c := job.NewClaimer(slowJobs{Store: nil, delay: 2 * time.Second}, ops, nil, nil, job.WithClaimerClock(time.Now))

		if err := pollOnce(t, c); !errors.Is(err, errGiveBackJobRead) {
			t.Fatalf("Claim = %v, want the read error", err)
		}

		// Each read takes 2 seconds, so the third one passes the limit.
		if got := ops.backs(); got != 3 {
			t.Fatalf("give-backs = %d, want 3", got)
		}
	})
}

// slowFirstJob is a job.Store that needs 6 seconds to fail the read of job-1,
// and reads each other job.
type slowFirstJob struct{ *unwrittenJobs }

// Get implements job.Store.
func (s slowFirstJob) Get(ctx context.Context, id job.ID) (job.Job, error) {
	if id == "job-1" {
		return slowJobs{Store: nil, delay: 6 * time.Second}.Get(ctx, id)
	}

	return s.unwrittenJobs.Get(ctx, id)
}

// Apply implements job.Store. It accepts each change.
func (s slowFirstJob) Apply(
	_ context.Context, _ job.Change, _ namespace.Fence, _ []audit.Entry,
) (job.Job, error) {
	return s.j, nil
}

// TestSlowFirstJobDoesNotBlockTheQueue proves that a poll tries one more
// operation when the first one alone took longer than the limit.
//
// Removal test: set minHeld to 1.
func TestSlowFirstJobDoesNotBlockTheQueue(t *testing.T) {
	t.Parallel()

	unit, held := claimerUnit(t)

	synctest.Test(t, func(t *testing.T) {
		ops := newHeldOps(2)
		jobs := slowFirstJob{&unwrittenJobs{Store: nil, j: claimerJob(unit, held.ID), err: nil}}
		jobs.j.State = job.StateDispatched
		c := job.NewClaimer(jobs, ops, failingNamespaces{ns: held, err: nil}, noGates{},
			job.WithClaimerClock(time.Now))

		if err := pollOnce(t, c); err != nil {
			t.Fatalf("Claim = %v, want the second job", err)
		}

		if want := []string{"back op-1"}; !slices.Equal(ops.events, want) {
			t.Fatalf("calls = %q, want %q", ops.events, want)
		}
	})
}

// namelessOps is a queue of one operation whose key names no job, with a Fail
// that does not work.
type namelessOps struct{ unwrittenOps }

// Claim implements durable.Store.
func (o namelessOps) Claim(ctx context.Context, r durable.ClaimRequest) (durable.Operation, error) {
	op, err := o.unwrittenOps.Claim(ctx, r)
	op.Key = "no job"

	return op, err
}

// TestGiveBackOfANamelessOperationHasNoEntry proves that an operation that names
// no job goes back with no audit entry: the entry would have no object.
//
// Removal test: write the entry of each held operation.
func TestGiveBackOfANamelessOperationHasNoEntry(t *testing.T) {
	t.Parallel()

	ops := newHeldOps(1)
	ctr := claimdenial.New(claimerClock)
	c := job.NewClaimer(slowJobs{Store: nil, delay: 0}, namelessOps{unwrittenOps{ops}}, nil, nil,
		job.WithClaimerClock(claimerClock), job.WithGiveBackAudit(ops, ctr.Count, ctr.Drain))

	if err := pollOnce(t, c); !errors.Is(err, errUnwritten) {
		t.Fatalf("Claim = %v, want %v", err, errUnwritten)
	}

	if want := []string{"back op-1"}; !slices.Equal(ops.events, want) {
		t.Fatalf("calls = %q, want %q", ops.events, want)
	}
}

// TestPollHidesALostGiveBack proves that a lost claim and a canceled operation at
// the give-back are not errors of the poll.
//
// Removal test: remove one of the two errors from giveBack.
func TestPollHidesALostGiveBack(t *testing.T) {
	t.Parallel()

	for _, lost := range []error{durable.ErrClaimLost, durable.ErrCanceled} {
		ops := newHeldOps(1)
		ops.giveBack = lost

		if err := pollOnce(t, ops.claimer()); !errors.Is(err, errGiveBackJobRead) || errors.Is(err, lost) {
			t.Errorf("Claim = %v, want only the read error", err)
		}
	}
}

// TestGiveBackLogsOneLine proves that the log of a give-back holds no password
// and no line break of an error.
//
// Removal test: log one of the values with no logText.
func TestGiveBackLogsOneLine(t *testing.T) {
	t.Parallel()

	hostile := fmt.Errorf("%w: "+"read postgres://"+"user:"+"hidden"+"@db: down\nlevel=INFO", errUnwritten)

	var out bytes.Buffer

	ops := newHeldOps(1)
	ops.giveBack = hostile
	jobs := &failingJobs{Store: nil, j: jobIn(job.StateDispatched, nil), err: hostile}
	c := job.NewClaimer(jobs, ops, nil, nil, job.WithClaimerClock(claimerClock),
		job.WithClaimerLogger(slog.New(slog.NewTextHandler(&out, nil))))

	if err := pollOnce(t, c); !errors.Is(err, hostile) {
		t.Fatalf("Claim = %v, want the read error", err)
	}

	// The cause and the error of the give-back are in one record.
	text := out.String()
	if strings.Contains(text, "hidden") || strings.Count(text, "@db: down?level=INFO") != 2 {
		t.Fatalf("log = %s, want both errors as one line with no password", text)
	}
}
