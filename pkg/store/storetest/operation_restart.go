package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
)

// RestartWorld is one store of the cases of jobstore.Tx.RestartOperation.
type RestartWorld struct {
	Durable durable.Store
	// Restart runs RestartOperation in a write transaction of the job stores.
	Restart func(ctx context.Context, id durable.ID, last int64) error
	// Subscribe reports the committed starts of the kinds.
	Subscribe func(kinds []durable.Kind) (<-chan struct{}, func())
}

// restartKind is the kind of the operations of the cases.
const restartKind durable.Kind = "job.runner.restart"

// RunOperationRestart checks jobstore.Tx.RestartOperation: it makes a
// succeeded operation pending with no step and a token that goes on, it leaves
// an open operation as it is, and it refuses each other one.
func RunOperationRestart(t *testing.T, newWorld func(t *testing.T) RestartWorld) {
	t.Helper()

	for _, tc := range []struct {
		name string
		// end brings the operation of the claim c to its state.
		end  func(ctx context.Context, s durable.Store, c durable.Claim) error
		want error
		// state is the state of the operation after the restart.
		state durable.State
		steps int
	}{
		{"succeeded", complete, nil, durable.StatePending, 0},
		{"pending", release, nil, durable.StatePending, 1},
		{
			"running", func(context.Context, durable.Store, durable.Claim) error { return nil },
			nil, durable.StateRunning, 1,
		},
		{"failed", func(ctx context.Context, s durable.Store, c durable.Claim) error {
			return s.Fail(ctx, c, durable.Failure{Message: "no", Final: true, RetryAfter: 0})
		}, durable.ErrFinished, durable.StateFailed, 1},
		{"canceled", func(ctx context.Context, s durable.Store, c durable.Claim) error {
			return errors.Join(s.Release(ctx, c), s.Cancel(ctx, c.Operation))
		}, durable.ErrFinished, durable.StateCanceled, 1},
		{"ended by a later claim", completeLater, durable.ErrFinished, durable.StateSucceeded, 1},
		{"given back by a later claim", releaseLater, durable.ErrFinished, durable.StatePending, 1},
		{"held by a later claim", func(ctx context.Context, s durable.Store, c durable.Claim) error {
			_, err := claimLater(ctx, s, c)

			return err
		}, durable.ErrFinished, durable.StateRunning, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			c := restartClaim(t, w)

			if err := tc.end(t.Context(), w.Durable, c); err != nil {
				t.Fatalf("end the operation = %v", err)
			}

			if err := w.Restart(t.Context(), c.Operation, c.Token); !errors.Is(err, tc.want) {
				t.Fatalf("RestartOperation = %v, want %v", err, tc.want)
			}

			// Only the run of a succeeded operation starts with no step.
			op, err := w.Durable.Get(t.Context(), c.Operation)
			if err != nil || op.State != tc.state || len(op.Steps) != tc.steps {
				t.Fatalf("operation = %s with %d steps, %v; want %s with %d", op.State, len(op.Steps), err,
					tc.state, tc.steps)
			}
		})
	}

	t.Run("the next claim", func(t *testing.T) {
		t.Parallel()
		checkNextClaim(t, newWorld(t))
	})

	t.Run("the last claim that the caller knows", func(t *testing.T) {
		t.Parallel()
		checkRestartLast(t, newWorld(t))
	})

	t.Run("a runner that refused", func(t *testing.T) {
		t.Parallel()
		checkRestartAvoidance(t, newWorld(t))
	})

	t.Run("the counters and the signal", func(t *testing.T) {
		t.Parallel()
		checkRestartCounters(t, newWorld(t))
	})

	t.Run("the expiries of the run before", func(t *testing.T) {
		t.Parallel()
		checkRestartExpiries(t, newWorld(t))
	})

	t.Run("an unknown operation", func(t *testing.T) {
		t.Parallel()

		if err := newWorld(t).Restart(t.Context(), "op-gone", 1); !errors.Is(err, durable.ErrNotFound) {
			t.Fatalf("RestartOperation = %v, want ErrNotFound", err)
		}
	})
}

// checkNextClaim proves that the claim after a restart gets a larger token and
// that the claim before it is not live.
func checkNextClaim(t *testing.T, w RestartWorld) {
	t.Helper()

	first := restartClaim(t, w)

	err := errors.Join(
		w.Durable.Complete(t.Context(), first),
		w.Restart(t.Context(), first.Operation, first.Token),
	)
	if err != nil {
		t.Fatalf("complete and restart = %v", err)
	}

	next := restartClaim(t, w)
	if next.Operation != first.Operation || next.Token <= first.Token {
		t.Fatalf("next claim = %+v, want the operation %s and a token above %d", next, first.Operation, first.Token)
	}

	if err := w.Durable.Complete(t.Context(), first); !errors.Is(err, durable.ErrClaimLost) {
		t.Fatalf("Complete with the claim before the restart = %v, want ErrClaimLost", err)
	}
}

// complete completes the operation of c.
func complete(ctx context.Context, s durable.Store, c durable.Claim) error {
	return s.Complete(ctx, c)
}

// release gives the operation of c back.
func release(ctx context.Context, s durable.Store, c durable.Claim) error {
	return s.Release(ctx, c)
}

// claimLater gives the operation of c back and claims it again.
func claimLater(ctx context.Context, s durable.Store, c durable.Claim) (durable.Claim, error) {
	if err := s.Release(ctx, c); err != nil {
		return c, err
	}

	op, err := s.Claim(ctx, restartRequest())

	return op.Claim, err
}

// completeLater completes the operation of c with a later claim.
func completeLater(ctx context.Context, s durable.Store, c durable.Claim) error {
	later, err := claimLater(ctx, s, c)

	return errors.Join(err, s.Complete(ctx, later))
}

// releaseLater gives the operation of c back with a later claim.
func releaseLater(ctx context.Context, s durable.Store, c durable.Claim) error {
	later, err := claimLater(ctx, s, c)

	return errors.Join(err, s.Release(ctx, later))
}

// checkRestartLast proves that a caller that knows no claim restarts only an
// operation with no claim, and that -1 turns the check off.
func checkRestartLast(t *testing.T, w RestartWorld) {
	t.Helper()

	op, _, err := w.Durable.Start(t.Context(), durable.StartRequest{
		Key: "restart-fresh", Kind: restartKind + ".fresh", Version: 1, Input: nil,
	})
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	// A restore can lose the operation of a held phase, so the next dispatch has
	// a new operation with no claim.
	for _, last := range []int64{0, 1} {
		if err := w.Restart(t.Context(), op.ID, last); err != nil {
			t.Fatalf("RestartOperation with no claim after the claim %d = %v", last, err)
		}
	}

	c := restartClaim(t, w)
	if err := w.Durable.Complete(t.Context(), c); err != nil {
		t.Fatalf("Complete = %v", err)
	}

	if err := w.Restart(t.Context(), c.Operation, 0); !errors.Is(err, durable.ErrFinished) {
		t.Fatalf("RestartOperation of a claim that the caller does not know = %v, want ErrFinished", err)
	}

	if err := w.Restart(t.Context(), c.Operation, -1); err != nil {
		t.Fatalf("RestartOperation with no check = %v", err)
	}
}

// checkRestartAvoidance proves that a runner that refused the run before can claim
// the next run at once.
func checkRestartAvoidance(t *testing.T, w RestartWorld) {
	t.Helper()

	c := restartClaim(t, w)
	avoid := durable.Avoidance{Owners: []string{c.Owner}, For: time.Hour}

	if err := w.Durable.ReleaseAvoiding(t.Context(), c, avoid); err != nil {
		t.Fatalf("ReleaseAvoiding = %v", err)
	}

	other, err := w.Durable.Claim(t.Context(), durable.ClaimRequest{
		Owner: "runner-2", Kinds: []durable.Kind{restartKind}, MaxVersions: nil, Lease: time.Hour,
		TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("Claim of the other runner = %v", err)
	}

	err = errors.Join(
		w.Durable.Complete(t.Context(), other.Claim),
		w.Restart(t.Context(), c.Operation, other.Claim.Token),
	)
	if err != nil {
		t.Fatalf("complete and restart = %v", err)
	}

	if next := claimRestartKind(t, w); next.Operation != c.Operation {
		t.Fatalf("claim after the restart = %+v, want the operation %s", next, c.Operation)
	}
}

// checkRestartCounters proves that the failures of the run before do not count
// for the next run, and that a runner that waits hears of the restart.
func checkRestartCounters(t *testing.T, w RestartWorld) {
	t.Helper()

	c := restartClaim(t, w)

	fail := durable.Failure{Message: "once", Final: false, RetryAfter: 0}
	if err := w.Durable.Fail(t.Context(), c, fail); err != nil {
		t.Fatalf("Fail = %v", err)
	}

	next := claimRestartKind(t, w)
	if err := w.Durable.Complete(t.Context(), next); err != nil {
		t.Fatalf("Complete = %v", err)
	}

	wake, stop := w.Subscribe([]durable.Kind{restartKind})
	defer stop()

	if err := w.Restart(t.Context(), c.Operation, next.Token); err != nil {
		t.Fatalf("RestartOperation = %v", err)
	}

	select {
	case <-wake:
	default:
		t.Error("the restart sent no start signal")
	}

	op, err := w.Durable.Get(t.Context(), c.Operation)
	if err != nil || op.Failures != 0 || op.LastError != "" || op.CancelRequested {
		t.Fatalf("operation = %+v, %v; want no failure and no cancel request", op, err)
	}
}

// restartLease is the lease of a claim whose expiry a case waits for.
const restartLease = 20 * time.Millisecond

// checkRestartExpiries proves that the expiries of the run before do not count for the
// next run, also when an owner of that run writes its heartbeat only later. The
// check of the expiries then finds none, so the counts never go below 0.
func checkRestartExpiries(t *testing.T, w RestartWorld) {
	t.Helper()

	beats, ok := w.Durable.(durable.HeartbeatStore)
	if !ok {
		t.Fatalf("store %T does not implement durable.HeartbeatStore", w.Durable)
	}

	req := durable.StartRequest{Key: "restart/expiries", Kind: restartKind, Version: 1, Input: nil}
	if _, _, err := w.Durable.Start(t.Context(), req); err != nil {
		t.Fatalf("Start = %v", err)
	}

	claim := func(owner string, lease time.Duration) durable.Operation {
		op, err := w.Durable.Claim(t.Context(), durable.ClaimRequest{
			Owner: owner, Kinds: []durable.Kind{restartKind}, MaxVersions: nil, Lease: lease, TakeCanceled: false,
		})
		if err != nil {
			t.Fatalf("Claim of %s = %v", owner, err)
		}

		return op
	}

	// The claim of runner-1 expires with no heartbeat, and the claim of
	// runner-2 with a later one.
	waitForExpiry(t, beats, claim("runner-1", restartLease).Claim)
	waitForExpiry(t, beats, claim("runner-2", restartLease).Claim)

	if err := beats.Beat(t.Context(), "runner-2", time.Hour); err != nil {
		t.Fatalf("Beat of runner-2 = %v", err)
	}

	last := claim("runner-3", time.Hour)
	if last.Expiries != 1 || last.LivingExpiries != 1 {
		t.Fatalf("claim of runner-3 = %+v, want 1 expiry and 1 living expiry", last)
	}

	err := errors.Join(w.Durable.Complete(t.Context(), last.Claim), w.Restart(t.Context(), last.ID, last.Claim.Token),
		beats.Beat(t.Context(), "runner-1", time.Hour))
	if err != nil {
		t.Fatalf("complete, restart and beat of runner-1 = %v", err)
	}

	none := durable.ExpiryCounts{Expiries: 0, Living: 0}

	next := claim("runner-3", time.Hour)
	if got := (durable.ExpiryCounts{Expiries: next.Expiries, Living: next.LivingExpiries}); got != none {
		t.Fatalf("expiries after the restart = %+v, want none", got)
	}

	if got, err := w.Durable.RecheckExpiries(t.Context(), next.Claim); err != nil || got != none {
		t.Fatalf("RecheckExpiries after the restart = %+v, %v; want none", got, err)
	}
}

// waitForExpiry waits until the clock of the store passes the expiry of c.
func waitForExpiry(t *testing.T, beats durable.HeartbeatStore, c durable.Claim) {
	t.Helper()

	for range int(startClaimExpiryWait / startClaimPoll) {
		beat, err := beats.LastBeat(t.Context())
		if err != nil {
			t.Fatalf("LastBeat = %v", err)
		}

		if beat.Now.After(c.ExpiresAt) {
			return
		}

		select {
		case <-t.Context().Done():
			t.Fatalf("wait for the expiry of the claim: %v", t.Context().Err())
		case <-time.After(startClaimPoll):
		}
	}

	t.Fatalf("the clock of the store did not pass the expiry of the claim within %v", startClaimExpiryWait)
}

// restartClaim starts the operation of the cases, or reads it, claims it and
// records one step.
func restartClaim(t *testing.T, w RestartWorld) durable.Claim {
	t.Helper()

	req := durable.StartRequest{Key: "restart/0", Kind: restartKind, Version: 1, Input: nil}
	if _, _, err := w.Durable.Start(t.Context(), req); err != nil {
		t.Fatalf("Start = %v", err)
	}

	c := claimRestartKind(t, w)

	if err := w.Durable.RecordStep(t.Context(), c.Step("one"), nil); err != nil {
		t.Fatalf("RecordStep = %v", err)
	}

	return c
}

// restartRequest is the claim request of the cases.
func restartRequest() durable.ClaimRequest {
	return durable.ClaimRequest{
		Owner: "runner-1", Kinds: []durable.Kind{restartKind}, MaxVersions: nil, Lease: time.Hour,
		TakeCanceled: false,
	}
}

// claimRestartKind claims the operation of the cases.
func claimRestartKind(t *testing.T, w RestartWorld) durable.Claim {
	t.Helper()

	op, err := w.Durable.Claim(t.Context(), restartRequest())
	if err != nil {
		t.Fatalf("Claim = %v", err)
	}

	return op.Claim
}
