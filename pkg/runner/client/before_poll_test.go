package client_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/client"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// errNotReady is the error of a host that cannot start its sandbox.
var errNotReady = errors.New("no /dev/kvm\non this host")

// hookLoop returns a loop with the real ticker of the test bubble, the server srv
// and the hook before.
func hookLoop(
	t *testing.T, srv *fakeServer, before func(context.Context) error, concurrency int,
) (*client.Loop, logCapture) {
	t.Helper()

	logs := newLogCapture()

	cfg := testConfig(t, srv, newFakeTicks())
	cfg.Ticker, cfg.Logger, cfg.Concurrency = nil, slog.New(logs), concurrency
	cfg.Random = func(int64) int64 { return 0 }
	cfg.BeforePoll = before

	l, err := client.New(cfg)
	if err != nil {
		t.Fatalf("New = %v", err)
	}

	return l, logs
}

// noHandler fails t when the loop runs work.
func noHandler(t *testing.T) client.Handler {
	t.Helper()

	return func(context.Context, protocol.Work) error {
		t.Error("the handler ran")

		return nil
	}
}

// TestLoopPollsOnlyAfterTheCheck checks that BeforePoll runs before each poll, and
// that the loop does not poll after an error.
//
// Removal test: ignore the error of BeforePoll in beforePoll.
func TestLoopPollsOnlyAfterTheCheck(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		srv := newFakeServer(map[string][]answer{protocol.PathPoll: {noWork(), retired()}})
		calls := 0

		l, logs := hookLoop(t, srv, func(context.Context) error {
			calls++

			// Calls 1 and 2 fail, 3 gives the first poll, and 4 the second one.
			if want := max(calls-3, 0); srv.count(protocol.PathPoll) != want {
				t.Errorf("polls before the check %d = %d, want %d", calls, srv.count(protocol.PathPoll), want)
			}

			if calls < 3 {
				return errNotReady
			}

			return nil
		}, 1)

		if err := l.Run(t.Context(), noHandler(t)); !errors.Is(err, client.ErrRetired) {
			t.Fatalf("Run = %v, want ErrRetired", err)
		}

		if polls := srv.count(protocol.PathPoll); calls != 4 || polls != 2 {
			t.Fatalf("checks = %d and polls = %d, want 4 and 2", calls, polls)
		}

		// The text of the error has no line break in the log.
		want := map[string]string{"error.text": "no /dev/kvmon this host"}
		if !logs.hasAttrs("the check before the poll failed", want) {
			t.Errorf("records = %+v, want one of the failed check with %v", logs.all(), want)
		}
	})
}

// TestDrainEndsTheCheckBeforeThePoll checks that a drain ends the context of a
// running BeforePoll, and that the loop then ends with no poll, whatever the check
// returns.
//
// Removal test: remove the call of endBeforePoll in endAfterWork, or the drain case
// of beforePoll.
func TestDrainEndsTheCheckBeforeThePoll(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]drainCase{
		"the check fails":                    {errNotReady, false},
		"the check succeeds":                 {nil, false},
		"the server drains, the check fails": {errNotReady, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, tc.run)
		})
	}
}

// drainCase is a drain during the check: by the server or by the program.
type drainCase struct {
	result     error
	fromServer bool
}

func (tc drainCase) run(t *testing.T) {
	srv := newFakeServer(map[string][]answer{
		protocol.PathHeartbeat: {ok(protocol.HeartbeatResponse{
			Cancel: nil, Lost: nil, RotateKey: false, Draining: tc.fromServer,
		})},
	})

	var (
		l    *client.Loop
		logs logCapture
	)

	l, logs = hookLoop(t, srv, func(ctx context.Context) error {
		if !tc.fromServer {
			l.Drain()
		}

		<-ctx.Done()

		return tc.result
	}, 1)

	checkNoPoll(t.Context(), t, l, srv, logs)
}

// checkNoPoll runs l and fails t unless Run returns nil with no poll and no warning.
func checkNoPoll(ctx context.Context, t *testing.T, l *client.Loop, srv *fakeServer, logs logCapture) {
	t.Helper()

	if err := l.Run(ctx, noHandler(t)); err != nil {
		t.Fatalf("Run = %v, want nil", err)
	}

	if polls := srv.count(protocol.PathPoll); polls != 0 {
		t.Errorf("polls = %d, want none", polls)
	}

	if logs.has(slog.LevelWarn, "the check before the poll failed", "") {
		t.Error("the end of the check by the loop is a warning")
	}
}

// TestStopEndsTheCheckBeforeThePoll checks that the end of the context of Run ends
// a running BeforePoll.
func TestStopEndsTheCheckBeforeThePoll(t *testing.T) {
	t.Parallel()

	for name, result := range map[string]error{"the check fails": errNotReady, "the check succeeds": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				ctx, stop := context.WithCancel(t.Context())
				srv := newFakeServer(nil)

				l, logs := hookLoop(t, srv, func(ctx context.Context) error {
					stop()
					<-ctx.Done()

					return result
				}, 1)

				checkNoPoll(ctx, t, l, srv, logs)
			})
		})
	}
}

// TestFailedChecksWaitLonger checks that the wait after each failed check in a row
// has a higher upper bound.
func TestFailedChecksWaitLonger(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var (
			l     *client.Loop
			waits []time.Duration
		)

		srv := newFakeServer(nil)
		cfg := testConfig(t, srv, newFakeTicks())
		cfg.Random = func(n int64) int64 { return n - 1 }
		cfg.Ticker = func(d time.Duration) (<-chan time.Time, func()) {
			if d == runner.HeartbeatEvery {
				return nil, func() {}
			}

			waits = append(waits, d)
			c := make(chan time.Time, 1)
			c <- testNow()

			return c, func() {}
		}
		cfg.BeforePoll = func(context.Context) error {
			if len(waits) == 3 {
				l.Drain()
			}

			return errNotReady
		}

		var err error
		if l, err = client.New(cfg); err != nil {
			t.Fatalf("New = %v", err)
		}

		if err := l.Run(t.Context(), noHandler(t)); err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}

		if len(waits) != 3 || waits[1] <= waits[0] || waits[2] <= waits[1] {
			t.Fatalf("waits = %v, want 3 that grow", waits)
		}
	})
}

// TestTheCheckHoldsNoRunningClaim checks that the heartbeats and a running claim go
// on while BeforePoll runs.
func TestTheCheckHoldsNoRunningClaim(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		srv := newFakeServer(map[string][]answer{
			protocol.PathPoll: {ok(work(runner.DefaultLease)), noWork()},
			protocol.PathClaimRenew: {ok(protocol.RenewResponse{
				ExpiresAt: testNow().Add(runner.DefaultLease), Lease: protocol.FromStd(runner.DefaultLease),
				Canceled: false, SessionOpen: false,
			})},
			protocol.PathHeartbeat: {ok(protocol.HeartbeatResponse{
				Cancel: nil, Lost: nil, RotateKey: false, Draining: false,
			})},
		})

		checks := 0

		l, _ := hookLoop(t, srv, func(ctx context.Context) error {
			checks++
			if checks == 1 {
				return nil
			}

			<-ctx.Done()

			return ctx.Err()
		}, 2)

		err := l.Run(t.Context(), func(ctx context.Context, _ protocol.Work) error {
			synctest.Wait()

			before := srv.count(protocol.PathHeartbeat)

			later, end := context.WithTimeout(t.Context(), 2*runner.DefaultLease)
			defer end()

			select {
			case <-ctx.Done():
				t.Errorf("the claim ended during the check: %v", context.Cause(ctx))
			case <-later.Done():
			}

			if srv.count(protocol.PathHeartbeat) == before || srv.count(protocol.PathClaimRenew) == 0 {
				t.Error("no heartbeat or no renewal during the check")
			}

			l.Drain()

			return nil
		})
		if err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}

		if polls := srv.count(protocol.PathPoll); polls != 1 {
			t.Errorf("polls = %d, want 1: the second check did not end", polls)
		}
	})
}
