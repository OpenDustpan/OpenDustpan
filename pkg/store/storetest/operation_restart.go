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
	Restart func(ctx context.Context, id durable.ID) error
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
		end  func(s durable.Store, ctx context.Context, c durable.Claim) error
		want error
		// state is the state of the operation after the restart.
		state durable.State
		steps int
	}{
		{"succeeded", durable.Store.Complete, nil, durable.StatePending, 0},
		{"pending", durable.Store.Release, nil, durable.StatePending, 1},
		{
			"running", func(durable.Store, context.Context, durable.Claim) error { return nil },
			nil, durable.StateRunning, 1,
		},
		{"failed", func(s durable.Store, ctx context.Context, c durable.Claim) error {
			return s.Fail(ctx, c, durable.Failure{Message: "no", Final: true, RetryAfter: 0})
		}, durable.ErrFinished, durable.StateFailed, 1},
		{"canceled", func(s durable.Store, ctx context.Context, c durable.Claim) error {
			return errors.Join(s.Release(ctx, c), s.Cancel(ctx, c.Operation))
		}, durable.ErrFinished, durable.StateCanceled, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			c := restartClaim(t, w)

			if err := tc.end(w.Durable, t.Context(), c); err != nil {
				t.Fatalf("end the operation = %v", err)
			}

			if err := w.Restart(t.Context(), c.Operation); !errors.Is(err, tc.want) {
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

	t.Run("a runner that refused", func(t *testing.T) {
		t.Parallel()
		checkRestartAvoidance(t, newWorld(t))
	})

	t.Run("the counters and the signal", func(t *testing.T) {
		t.Parallel()
		checkRestartCounters(t, newWorld(t))
	})

	t.Run("an unknown operation", func(t *testing.T) {
		t.Parallel()

		if err := newWorld(t).Restart(t.Context(), "op-gone"); !errors.Is(err, durable.ErrNotFound) {
			t.Fatalf("RestartOperation = %v, want ErrNotFound", err)
		}
	})
}

// checkNextClaim proves that the claim after a restart gets a larger token and
// that the claim before it is not live.
func checkNextClaim(t *testing.T, w RestartWorld) {
	t.Helper()

	first := restartClaim(t, w)

	if err := errors.Join(w.Durable.Complete(t.Context(), first), w.Restart(t.Context(), first.Operation)); err != nil {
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

	err = errors.Join(w.Durable.Complete(t.Context(), other.Claim), w.Restart(t.Context(), c.Operation))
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

	if err := w.Restart(t.Context(), c.Operation); err != nil {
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

// claimRestartKind claims the operation of the cases.
func claimRestartKind(t *testing.T, w RestartWorld) durable.Claim {
	t.Helper()

	op, err := w.Durable.Claim(t.Context(), durable.ClaimRequest{
		Owner: "runner-1", Kinds: []durable.Kind{restartKind}, MaxVersions: nil, Lease: time.Hour,
		TakeCanceled: false,
	})
	if err != nil {
		t.Fatalf("Claim = %v", err)
	}

	return op.Claim
}
