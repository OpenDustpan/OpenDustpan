package durable_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/durable/durabletest"
)

// outage is the length of the database gap of the loop tests.
const outage = time.Minute

// gapError is the error of a store whose database cannot be reached.
func gapError() error { return storeerr.New(storeerr.ConnectionFailed, errNetwork) }

// TestUnavailableStepIsDeferred proves that a runner with no Deferred function
// gives back an attempt whose step could not reach the database, with no
// failure, and that a database that answers too late, or that has no free
// connection, counts.
func TestUnavailableStepIsDeferred(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		err      error
		deferred bool
	}{
		{"connection failed", storeerr.New(storeerr.ConnectionFailed, errNetwork), true},
		{"shutdown", storeerr.New(storeerr.Shutdown, errNetwork), true},
		{"read only", storeerr.New(storeerr.ReadOnly, errNetwork), true},
		{"statement timeout", storeerr.New(storeerr.StatementTimeout, errNetwork), false},
		{"capacity", storeerr.New(storeerr.Capacity, errNetwork), false},
		{"permanent error of a gap", durable.Permanent(gapError()), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := durabletest.NewMem().Store()
			step := newRecorder().step("one", func(context.Context, durable.StepContext) ([]byte, error) {
				return nil, fmt.Errorf("write: %w", tc.err)
			})
			op := start(t, store, "k")
			err := newTestRunner(t, store, "a", step).RunOnce(t.Context())
			got := mustGet(t, store, op.ID)

			if tc.deferred {
				if !errors.Is(err, durable.ErrDeferred) || got.State != durable.StatePending || got.Failures != 0 {
					t.Fatalf(
						"RunOnce = %v with operation %+v, want ErrDeferred and a pending operation with no failure",
						err,
						got,
					)
				}

				return
			}

			if err != nil || got.Failures != 1 {
				t.Fatalf("RunOnce = %v with operation %+v, want one counted failure", err, got)
			}
		})
	}
}

// expiredHolder is the owner of the claims that expire.
const expiredHolder = "holder"

// recheckStore runs before each RecheckExpiries, and answers its error when it
// is not nil.
type recheckStore struct {
	durable.Store

	before func() error
}

func (s recheckStore) RecheckExpiries(ctx context.Context, c durable.Claim) (int, error) {
	if err := s.before(); err != nil {
		return 0, err
	}

	return s.Store.RecheckExpiries(ctx, c)
}

// TestExpiryLimitChecksExpiriesAgain proves that a runner checks the counted
// expiries again before it ends an operation: holders that lived through a gap
// never end it, holders that crashed do, and an expiry that the store could not
// check again does not.
func TestExpiryLimitChecksExpiriesAgain(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		recheck  func(t *testing.T, beats durable.HeartbeatStore) error
		wantErr  error
		state    durable.State
		expiries int
		failures int
	}{
		{"the holders crashed", func(*testing.T, durable.HeartbeatStore) error {
			return nil
		}, nil, durable.StateFailed, 3, 1},
		{"the holder beat after the takeover", func(t *testing.T, beats durable.HeartbeatStore) error {
			t.Helper()

			return beats.Beat(t.Context(), expiredHolder, time.Second)
		}, nil, durable.StateSucceeded, 0, 0},
		{"the database cannot be reached", func(*testing.T, durable.HeartbeatStore) error {
			return gapError()
		}, durable.ErrDeferred, durable.StatePending, 3, 0},
		{"the check fails", func(*testing.T, durable.HeartbeatStore) error {
			return errNetwork
		}, nil, durable.StatePending, 3, 1},
		{"the claim is lost", func(*testing.T, durable.HeartbeatStore) error {
			return durable.ErrClaimLost
		}, nil, durable.StateRunning, 3, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				got, err := runAfterThreeExpiries(t, tc.recheck)
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("RunOnce = %v, want %v", err, tc.wantErr)
				}

				if got.State != tc.state || got.Expiries != tc.expiries || got.Failures != tc.failures {
					t.Fatalf("operation = %+v, want %s with %d expiries and %d failures",
						got, tc.state, tc.expiries, tc.failures)
				}

				if got.State == durable.StateFailed && !strings.Contains(got.LastError, "3 holders stopped") {
					t.Fatalf("last error = %q, want the expiry limit", got.LastError)
				}
			})
		})
	}
}

// runAfterThreeExpiries expires three claims of one operation of expiredHolder,
// runs the operation one time with recheck before the check of the expiries,
// and returns the operation and the error of the run.
func runAfterThreeExpiries(
	t *testing.T, recheck func(t *testing.T, beats durable.HeartbeatStore) error,
) (durable.Operation, error) {
	t.Helper()

	mem := durabletest.NewMem().Store()

	beats, ok := mem.(durable.HeartbeatStore)
	if !ok {
		t.Fatalf("store %T keeps no heartbeats", mem)
	}

	op := start(t, mem, "k")
	expireClaims(t, mem, expiredHolder, 3)

	store := recheckStore{Store: mem, before: func() error { return recheck(t, beats) }}
	err := newTestRunner(t, store, "a", newRecorder().step("one", nil)).RunOnce(t.Context())

	return mustGet(t, mem, op.ID), err
}

// expireClaims claims the operation n times as holder, and lets each claim
// expire with no end write.
func expireClaims(t *testing.T, store durable.Store, holder string, n int) {
	t.Helper()

	for range n {
		_, err := store.Claim(t.Context(), durable.ClaimRequest{
			Owner: holder, Kinds: []durable.Kind{testKind}, MaxVersions: nil, Lease: time.Second,
			TakeCanceled: false,
		})
		if err != nil {
			t.Fatalf("claim: %v", err)
		}

		pause(t, 2*time.Second)
	}
}

// outageClaims is a store whose database does not answer: it counts the
// claims of operations and of ticks.
type outageClaims struct {
	durabletest.ScheduledStore

	calls atomic.Int32
}

func (s *outageClaims) Claim(context.Context, durable.ClaimRequest) (durable.Operation, error) {
	s.calls.Add(1)

	return durable.Operation{}, gapError()
}

func (s *outageClaims) ClaimTick(context.Context, durable.ScheduleSpec) (durable.Tick, error) {
	s.calls.Add(1)

	return durable.Tick{}, gapError()
}

func newOutageClaims() *outageClaims {
	return &outageClaims{ScheduledStore: durabletest.NewMem().ScheduleStore(0), calls: atomic.Int32{}}
}

// checkOutageCalls fails when a loop made no second call, or more than limit
// calls, during the outage.
func checkOutageCalls(t *testing.T, calls, limit int32) {
	t.Helper()

	if calls < 2 || calls > limit {
		t.Fatalf("store calls in an outage of %v = %d, want 2 to %d", outage, calls, limit)
	}
}

// TestClaimLoopBacksOffDuringOutage bounds the claims of a runner with the
// default waits while the database does not answer.
func TestClaimLoopBacksOffDuringOutage(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := newOutageClaims()

		cfg := testConfig(store, "a", newRecorder().step("one", nil))
		cfg.PollEvery = 0
		cfg.Lease = 0
		cfg.RenewEvery = 0

		stop := runInBackground(t, newRunner(t, cfg))

		pause(t, outage)
		stop()
		checkOutageCalls(t, store.calls.Load(), 12)
	})
}

// TestSchedulesBackOffDuringOutage bounds the tick claims of one schedule with
// the default waits while the database does not answer.
func TestSchedulesBackOffDuringOutage(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		store := newOutageClaims()

		cfg := schedulerConfig(store, 0, sweepSpec(time.Second))
		cfg.ErrorBackoff = durable.Backoff{Base: 0, Max: 0}

		stop := runScheduler(t, newScheduler(t, cfg))

		pause(t, outage)
		stop()
		checkOutageCalls(t, store.calls.Load(), 12)
	})
}

// TestRandomDelayStaysInTheUpperHalf proves the bounds of the delay with its
// own random source, and that the delay is random.
func TestRandomDelayStaysInTheUpperHalf(t *testing.T) {
	t.Parallel()

	b := durable.Backoff{Base: time.Second, Max: time.Minute}
	seen := map[time.Duration]bool{}

	for range 50 {
		d := b.RandomDelay(2)
		if d < time.Second || d > 2*time.Second {
			t.Fatalf("delay after attempt 2 = %v, want 1 to 2 seconds", d)
		}

		seen[d] = true
	}

	if len(seen) == 1 {
		t.Fatal("50 delays are the same, want random ones")
	}
}
