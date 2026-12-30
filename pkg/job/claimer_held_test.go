package job_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/claimdenial"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
)

var (
	errHeldClaim    = errors.New("the queue is down")
	errHeldGiveBack = errors.New("the give-back failed")
)

// heldOps is a durable.Store with a queue of operations that no claimer can
// run, and an audit.ServerStore. events holds the order of the calls. Any other
// method of the port panics on the nil embedded interface.
type heldOps struct {
	durable.Store

	mu     sync.Mutex
	events []string
	// reasons holds the reason of each entry.
	reasons []string
	claims  int
	queue   int
	// afterClaim runs after each claim, with the number of claims. An error is
	// the answer of the store.
	afterClaim func(n int) error
	// giveBack is the answer to each give-back.
	giveBack error
	// stuck makes each give-back and each append wait for the end of its context.
	stuck bool
}

func newHeldOps(queue int) *heldOps {
	return &heldOps{
		Store: nil, mu: sync.Mutex{}, events: nil, reasons: nil, claims: 0, queue: queue,
		afterClaim: func(int) error { return nil }, giveBack: nil, stuck: false,
	}
}

// CountClaimable implements durable.Store.
func (o *heldOps) CountClaimable(context.Context, durable.ClaimRequest, int) (int64, error) {
	return int64(o.queue), nil
}

// Claim implements durable.Store.
func (o *heldOps) Claim(context.Context, durable.ClaimRequest) (durable.Operation, error) {
	o.mu.Lock()
	defer o.mu.Unlock()

	if o.claims == o.queue {
		return durable.Operation{}, durable.ErrNoWork
	}

	o.claims++
	if err := o.afterClaim(o.claims); err != nil {
		return durable.Operation{}, err
	}

	id := durable.ID(fmt.Sprintf("op-%d", o.claims))

	return durable.Operation{
		ID: id, Key: job.PhaseKey(job.ID(fmt.Sprintf("job-%d", o.claims)), 0), Kind: "", Version: 0, Input: nil,
		State: durable.StateRunning, Steps: nil, Attempt: 0, Failures: 0, Expiries: 0, LivingExpiries: 0,
		DeadlineReleases: 0, LastError: "",
		Claim:           durable.Claim{Operation: id, Owner: "runner-1", Token: 1, ExpiresAt: time.Time{}},
		CancelRequested: false, NotBefore: time.Time{}, CreatedAt: time.Time{}, UpdatedAt: time.Time{},
	}, nil
}

// GiveBack implements durable.Store. It fails on a context that ended, as a
// database does.
func (o *heldOps) GiveBack(ctx context.Context, c durable.Claim) error {
	if err := o.wait(ctx); err != nil {
		return err
	}

	o.add("back " + string(c.Operation))

	return o.giveBack
}

// AppendServer implements audit.ServerStore.
func (o *heldOps) AppendServer(ctx context.Context, e audit.Entry) (audit.Entry, error) {
	if err := o.wait(ctx); err != nil {
		return audit.Entry{}, err
	}

	o.add("audit " + e.JobID)
	o.mu.Lock()
	defer o.mu.Unlock()

	o.reasons = append(o.reasons, e.Reason)

	return e, nil
}

func (o *heldOps) wait(ctx context.Context) error {
	if o.stuck {
		<-ctx.Done()
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("the store: %w", err)
	}

	return nil
}

func (o *heldOps) add(event string) {
	o.mu.Lock()
	defer o.mu.Unlock()

	o.events = append(o.events, event)
}

// backs returns the number of the operations that were given back.
func (o *heldOps) backs() int {
	o.mu.Lock()
	defer o.mu.Unlock()

	n := 0

	for _, e := range o.events {
		if strings.HasPrefix(e, "back ") {
			n++
		}
	}

	return n
}

// claimer returns a claimer that cannot read any job of the queue.
func (o *heldOps) claimer(opts ...job.ClaimerOption) *job.DurableClaimer {
	ctr := claimdenial.New(claimerClock)
	jobs := &failingJobs{Store: nil, j: jobIn(job.StateDispatched, nil), err: errGiveBackJobRead}

	return job.NewClaimer(jobs, o, nil, nil, append([]job.ClaimerOption{
		job.WithClaimerClock(claimerClock), job.WithGiveBackAudit(o, ctr.Count, ctr.Drain),
	}, opts...)...)
}

func heldRequest() job.ClaimRequest {
	return job.ClaimRequest{
		Owner: "runner-1", Kinds: []durable.Kind{"job.phase"}, MaxVersions: nil, Lease: time.Minute, Labels: nil,
	}
}

// TestPollGivesBackEachHeldClaim proves that a poll gives back all the claims
// that it could not run, and writes the entries after the last give-back.
//
// Removal test: give back only the first claim, or write each entry next to its
// give-back.
func TestPollGivesBackEachHeldClaim(t *testing.T) {
	t.Parallel()

	ops := newHeldOps(3)

	if err := pollOnce(t, ops.claimer()); !errors.Is(err, errGiveBackJobRead) {
		t.Fatalf("Claim = %v, want the read error", err)
	}

	want := []string{"back op-1", "back op-2", "back op-3", "audit job-1", "audit job-2", "audit job-3"}
	if !slices.Equal(ops.events, want) {
		t.Fatalf("calls = %q, want %q", ops.events, want)
	}
}

// TestPollGivesBackOnEachEnd proves that a poll that ends on a canceled request
// or on an error of the store gives back the claims that it holds.
//
// Removal test: give back only after ErrNoWork, or with the context of the
// request.
func TestPollGivesBackOnEachEnd(t *testing.T) {
	t.Parallel()

	t.Run("store error", func(t *testing.T) {
		t.Parallel()

		ops := newHeldOps(5)
		ops.afterClaim = func(n int) error {
			if n == 3 {
				return errHeldClaim
			}

			return nil
		}

		if err := pollOnce(t, ops.claimer()); !errors.Is(err, errHeldClaim) {
			t.Fatalf("Claim = %v, want the error of the queue", err)
		}

		if got := ops.backs(); got != 2 {
			t.Fatalf("give-backs = %d, want 2", got)
		}
	})

	t.Run("canceled request", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		ops := newHeldOps(5)
		ops.afterClaim = func(n int) error {
			if n == 2 {
				cancel()
			}

			return nil
		}

		if _, err := ops.claimer().Claim(ctx, heldRequest()); !errors.Is(err, context.Canceled) {
			t.Fatalf("Claim = %v, want the cancel", err)
		}

		want := []string{"back op-1", "back op-2", "audit job-1", "audit job-2"}
		if !slices.Equal(ops.events, want) {
			t.Fatalf("calls = %q, want %q", ops.events, want)
		}
	})
}

// TestPollReturnsTheGiveBackError proves that a failed give-back is in the
// error of the poll.
//
// Removal test: do not join the error of the give-back.
func TestPollReturnsTheGiveBackError(t *testing.T) {
	t.Parallel()

	ops := newHeldOps(1)
	ops.giveBack = errHeldGiveBack

	err := pollOnce(t, ops.claimer())
	if !errors.Is(err, errGiveBackJobRead) || !errors.Is(err, errHeldGiveBack) {
		t.Fatalf("Claim = %v, want the read error and the give-back error", err)
	}
}

// TestStuckStoresHoldThePollForAShortTime proves that the end of a poll takes
// at most 10 seconds for all its claims together: a poll that found work holds
// the lease of that work, and the shortest lease is 30 seconds.
//
// Removal test: give each give-back or each entry a timeout of its own.
func TestStuckStoresHoldThePollForAShortTime(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ops := newHeldOps(10)
		ops.stuck = true
		tooLate := time.NewTimer(10*time.Second + 1)

		if err := pollOnce(t, ops.claimer()); !errors.Is(err, errGiveBackJobRead) {
			t.Fatalf("Claim = %v, want the read error", err)
		}

		select {
		case <-tooLate.C:
			t.Fatal("the poll took more than 10s")
		default:
		}
	})
}

// TestPollAtTheBoundCountsTheRest proves that a poll with only operations that
// it cannot run stops at its bound, gives them back, and counts the operations
// behind them.
//
// Removal test: do not count a poll that returns a read error.
func TestPollAtTheBoundCountsTheRest(t *testing.T) {
	t.Parallel()

	const bound, more = 64, 6

	var skipped int64

	ops := newHeldOps(bound + more)
	c := ops.claimer(job.WithPollSkipCounter(func(n int64) { skipped += n }))

	if err := pollOnce(t, c); !errors.Is(err, errGiveBackJobRead) {
		t.Fatalf("Claim = %v, want the read error", err)
	}

	if got := ops.backs(); got != bound || skipped != more {
		t.Fatalf("give-backs = %d, skipped = %d; want %d and %d", got, skipped, bound, more)
	}
}
