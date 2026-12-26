package stack_test

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/stack"
)

// instanceSkews are the differences between the clock of an instance and the
// clock of the database that the lease tests use.
func instanceSkews() map[string]time.Duration {
	return map[string]time.Duration{"ahead": time.Hour, "behind": -time.Hour}
}

// newSkewedUpdates is newUpdates with a clock of the instance that differs
// from the clock of the database by skew. The database keeps the time of
// f.clock less skew, so an Advance moves both.
func newSkewedUpdates(t *testing.T, skew time.Duration) (updatesFixture, func() time.Time) {
	t.Helper()

	f := newUpdates(t)
	database := func() time.Time { return f.clock.Now().Add(-skew) }
	f.store.dbNow = database

	return f, database
}

// TestLeaseFollowsTheDatabaseClock proves that the clock of the instance
// neither ends a live lease nor keeps an expired one, and that each new end
// counts from the clock of the database.
func TestLeaseFollowsTheDatabaseClock(t *testing.T) {
	t.Parallel()

	for name, skew := range instanceSkews() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, database := newSkewedUpdates(t, skew)
			s := f.started(t, stack.KindUpdate)

			checkStartedLease(t, s, database())

			f.clock.Advance(stack.DefaultLease - time.Second)

			checkLiveLease(t, f, s, database())

			f.clock.Advance(2 * time.Minute)
			checkExpiredLease(t, f, s)
		})
	}
}

// checkStartedLease checks that the start and the end of the lease of s count
// from now, the time of the database.
func checkStartedLease(t *testing.T, s stack.Started, now time.Time) {
	t.Helper()

	if want := now.Add(stack.DefaultLease); !s.Update.Lease.ExpiresAt.Equal(want) {
		t.Fatalf("lease end after the start = %v, want %v", s.Update.Lease.ExpiresAt, want)
	}

	if !s.Update.StartedAt.Equal(now) {
		t.Fatalf("start = %v, want %v", s.Update.StartedAt, now)
	}
}

// checkLiveLease checks that a renewal of s for two minutes counts from now,
// the time of the database, and that a save with the lease works.
func checkLiveLease(t *testing.T, f updatesFixture, s stack.Started, now time.Time) {
	t.Helper()

	ctx := t.Context()

	u, err := f.svc.Renew(ctx, f.ref, s.Update.ID, s.Token, 2*time.Minute)
	if err != nil {
		t.Fatalf("renew a live lease: %v", err)
	}

	if want := now.Add(2 * time.Minute); !u.Lease.ExpiresAt.Equal(want) {
		t.Fatalf("lease end after the renewal = %v, want %v", u.Lease.ExpiresAt, want)
	}

	if err = f.svc.SaveCheckpoint(ctx, f.ref, s.Update.ID, s.Token, checkpoint(1, envelope("{}"))); err != nil {
		t.Fatalf("save with a live lease: %v", err)
	}
}

// checkExpiredLease checks that each lease request of s fails with
// ErrLeaseExpired and stores nothing.
func checkExpiredLease(t *testing.T, f updatesFixture, s stack.Started) {
	t.Helper()

	ctx := t.Context()
	saves := f.store.saves

	if _, err := f.svc.Renew(ctx, f.ref, s.Update.ID, s.Token, time.Minute); !errors.Is(err, stack.ErrLeaseExpired) {
		t.Errorf("renew an expired lease: err = %v, want ErrLeaseExpired", err)
	}

	err := f.svc.SaveCheckpoint(ctx, f.ref, s.Update.ID, s.Token, checkpoint(2, envelope(`{"v":2}`)))
	if !errors.Is(err, stack.ErrLeaseExpired) {
		t.Errorf("save with an expired lease: err = %v, want ErrLeaseExpired", err)
	}

	_, err = f.svc.Complete(ctx, f.ref, s.Update.ID, s.Token, stack.StatusSucceeded)
	if !errors.Is(err, stack.ErrLeaseExpired) {
		t.Errorf("complete with an expired lease: err = %v, want ErrLeaseExpired", err)
	}

	if f.store.saves != saves {
		t.Errorf("saves after the refusals = %d, want %d", f.store.saves, saves)
	}

	if cp := f.store.checkpoints[s.Update.ID]; cp.Sequence != 1 {
		t.Errorf("checkpoint sequence after the refusals = %d, want 1", cp.Sequence)
	}
}

// TestLeaseNeedsTheTimeOfTheRead proves that a store that gives no time ends
// the lease: without the check, each lease would be live.
func TestLeaseNeedsTheTimeOfTheRead(t *testing.T) {
	t.Parallel()

	f := newUpdates(t)
	s := f.started(t, stack.KindUpdate)
	f.store.dbNow = func() time.Time { return time.Time{} }

	_, err := f.svc.Renew(t.Context(), f.ref, s.Update.ID, s.Token, time.Minute)
	if !errors.Is(err, stack.ErrLeaseExpired) {
		t.Fatalf("renew with no time of the read: err = %v, want ErrLeaseExpired", err)
	}
}
