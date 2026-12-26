package sessionkeysvc_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/sessionkeysvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/session"
)

// TestStaleRingReloadsOnDemand proves that a ring whose clock moved past the
// stale bound reads the store again at the next seal, and seals: the stale
// check measures the clock of the ring, so the reload follows that clock too.
func TestStaleRingReloadsOnDemand(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	h.Clock.Advance(session.RingStaleAfter + time.Minute)

	v, err := h.Ring.Sealer().SealAccess(t.Context(), access(h.Clock.Now()))
	if err != nil {
		t.Fatalf("seal on a stale ring = %v, want a reload and a seal", err)
	}

	h.Clock.Advance(session.RingStaleAfter + time.Minute)

	_, err = h.Ring.Sealer().OpenAccess(t.Context(), v, h.Clock.Now())
	if errors.Is(err, session.ErrRingStale) {
		t.Fatalf("open on a stale ring = %v, want a reload", err)
	}
}

// TestStaleRingThatCannotReloadRefuses proves that a stale ring whose store
// fails still refuses each seal: the reload on demand never skips the check.
func TestStaleRingThatCannotReloadRefuses(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	h.Clock.Advance(session.RingStaleAfter + time.Minute)
	h.Store.SetFailList(true)

	_, err := h.Ring.Sealer().SealAccess(t.Context(), access(h.Clock.Now()))
	if !errors.Is(err, session.ErrRingStale) {
		t.Fatalf("seal on a stale ring with a failed store = %v, want ErrRingStale", err)
	}
}

// TestStaleRingReloadsAtMostOnceEachInterval proves that a stale ring whose
// store fails reads the store at most once each KeyOnDemandReloadEvery, so a
// flood of seals cannot flood the store.
func TestStaleRingReloadsAtMostOnceEachInterval(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	h.Clock.Advance(session.RingStaleAfter + time.Minute)
	h.Store.SetFailList(true)

	before := h.Store.Lists()

	for range 50 {
		_, err := h.Ring.Sealer().SealAccess(t.Context(), access(h.Clock.Now()))
		if !errors.Is(err, session.ErrRingStale) {
			t.Fatalf("seal on a stale ring with a failed store = %v, want ErrRingStale", err)
		}
	}

	if got := h.Store.Lists() - before; got != 1 {
		t.Fatalf("store reads for 50 seals in one interval = %d, want 1", got)
	}

	h.Clock.Advance(session.KeyOnDemandReloadEvery)

	_, err := h.Ring.Sealer().SealAccess(t.Context(), access(h.Clock.Now()))
	if !errors.Is(err, session.ErrRingStale) {
		t.Fatalf("seal on a stale ring with a failed store = %v, want ErrRingStale", err)
	}

	if got := h.Store.Lists() - before; got != 2 {
		t.Fatalf("store reads after one more interval = %d, want 2", got)
	}
}

// TestStaleRingReloadRace proves that concurrent seals and opens on a stale
// ring read the store once: each seal succeeds and no open is refused as
// stale. Run it with -race.
func TestStaleRingReloadRace(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)

	v, err := h.Ring.Sealer().SealAccess(t.Context(), access(h.Clock.Now()))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}

	h.Clock.Advance(session.RingStaleAfter + time.Minute)

	before := h.Store.Lists()
	now := h.Clock.Now()

	var wg sync.WaitGroup

	errs := make(chan error, 64)

	for range 32 {
		wg.Go(func() {
			if _, err := h.Ring.Sealer().SealAccess(t.Context(), access(now)); err != nil {
				errs <- err
			}
		})
		wg.Go(func() {
			_, err := h.Ring.Sealer().OpenAccess(t.Context(), v, now)
			if errors.Is(err, session.ErrRingStale) {
				errs <- err
			}
		})
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		t.Errorf("concurrent call on a stale ring = %v, want a reload", err)
	}

	if got := h.Store.Lists() - before; got != 1 {
		t.Fatalf("store reads for 64 concurrent calls = %d, want 1", got)
	}
}

// slowKeyStore is a key store whose list waits while hold is not nil. A deaf
// store does not end the wait with the context.
type slowKeyStore struct {
	*sessionkeytest.MemKeyStore

	mu   sync.Mutex
	hold chan struct{}
	deaf bool
}

func (s *slowKeyStore) ListKeys(ctx context.Context) ([]session.WrappedKey, error) {
	s.mu.Lock()
	hold := s.hold
	s.mu.Unlock()

	if hold != nil && s.deaf {
		<-hold

		if ctx.Value(panicKey{}) != nil {
			panic("the key store panics")
		}
	} else if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return nil, fmt.Errorf("list the keys: %w", ctx.Err())
		}
	}

	keys, err := s.MemKeyStore.ListKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the keys: %w", err)
	}

	return keys, nil
}

// panicKey marks the context of a caller whose read of a deaf store panics.
type panicKey struct{}

// slowRing returns a stale ring over the store of h, whose next read waits
// until the caller closes the channel.
func slowRing(t *testing.T, h sessionkeytest.RingHarness, deaf bool) (*sessionkeysvc.Ring, chan struct{}) {
	t.Helper()

	store := &slowKeyStore{MemKeyStore: h.Store, mu: sync.Mutex{}, hold: nil, deaf: deaf}

	ring, err := sessionkeysvc.NewRing(t.Context(), sessionkeysvc.RingConfig{
		Store: store, Wrapper: h.Wrapper, Clock: h.Clock.Now,
		Setting: func(context.Context) (sessionkeysvc.RotationSetting, error) {
			return sessionkeysvc.RotationSetting{Layer: "default", Days: *h.Days}, nil
		},
		Logger: slog.New(slog.DiscardHandler), SealCountLimit: 0,
	})
	if err != nil {
		t.Fatalf("NewRing: %v", err)
	}

	h.Clock.Advance(session.RingStaleAfter + time.Minute)

	hold := make(chan struct{})

	store.mu.Lock()
	defer store.mu.Unlock()

	store.hold = hold

	return ring, hold
}

// sealLater starts a seal on ring, and returns when the seal waits or ended.
func sealLater(ctx context.Context, ring *sessionkeysvc.Ring, now time.Time) <-chan error {
	done := make(chan error, 1)

	go func() {
		_, err := ring.Sealer().SealAccess(ctx, access(now))
		done <- err
	}()

	synctest.Wait()

	return done
}

// TestStaleRingWaitsForTheReload proves that a caller that comes while another
// caller reads a stale ring waits and gets its key, also when the other caller
// is gone. A waiting caller whose context ends is refused at once.
//
// Removal test: return with no wait when another caller reads the ring, or read
// with the context of the first caller.
func TestStaleRingWaitsForTheReload(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := sessionkeytest.NewRingHarness(t)
		ring, hold := slowRing(t, h, false)
		before := h.Store.Lists()
		start := time.Now()

		first, leaveFirst := context.WithCancel(t.Context())
		third, leaveThird := context.WithCancel(t.Context())

		reader := sealLater(first, ring, h.Clock.Now())
		waiter := sealLater(t.Context(), ring, h.Clock.Now())
		gone := sealLater(third, ring, h.Clock.Now())

		leaveFirst()
		leaveThird()

		if err := <-gone; !errors.Is(err, session.ErrRingStale) || time.Since(start) != 0 {
			t.Errorf("seal whose context ended = %v after %v, want ErrRingStale at once", err, time.Since(start))
		}

		close(hold)

		if err := <-reader; err != nil {
			t.Errorf("seal of the caller that read = %v, want a seal", err)
		}

		if err := <-waiter; err != nil {
			t.Errorf("seal during the read = %v, want a wait and a seal", err)
		}

		if took := time.Since(start); took != 0 {
			t.Errorf("the callers waited %v after the end of the read, want 0", took)
		}

		if got := h.Store.Lists() - before; got != 1 {
			t.Errorf("store reads = %d, want 1", got)
		}
	})
}

// TestStaleRingSharesASlowRead proves that a store with no answer holds each
// caller for the limit of one read only, and that no waiting caller starts a
// read of its own.
//
// Removal test: remove the limit of the read, or let each waiting caller read.
func TestStaleRingSharesASlowRead(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := sessionkeytest.NewRingHarness(t)
		ring, _ := slowRing(t, h, false)
		start := time.Now()

		calls := make([]<-chan error, 0, 10)
		for range cap(calls) {
			calls = append(calls, sealLater(t.Context(), ring, h.Clock.Now()))
		}

		for _, done := range calls {
			if err := <-done; !errors.Is(err, session.ErrRingStale) {
				t.Errorf("seal with no answer of the store = %v, want ErrRingStale", err)
			}
		}

		if took := time.Since(start); took >= session.KeyOnDemandReloadEvery {
			t.Errorf("the callers waited %v, want less than %v", took, session.KeyOnDemandReloadEvery)
		}
	})
}

// TestStaleRingReadThatPanics proves that a read that panics ends the wait of
// the others at once, and that the ring can read again later.
//
// Removal test: end the read with no defer.
func TestStaleRingReadThatPanics(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := sessionkeytest.NewRingHarness(t)
		ring, hold := slowRing(t, h, true)
		start := time.Now()
		ended := make(chan any, 1)

		go func() {
			defer func() { ended <- recover() }()

			_, err := ring.Sealer().SealAccess(context.WithValue(t.Context(), panicKey{}, true), access(h.Clock.Now()))
			t.Errorf("seal with a read that panics = %v, want a panic", err)
		}()

		synctest.Wait()

		waiter := sealLater(t.Context(), ring, h.Clock.Now())

		close(hold)

		if <-ended == nil {
			t.Error("the read did not panic")
		}

		if err := <-waiter; !errors.Is(err, session.ErrRingStale) || time.Since(start) != 0 {
			t.Errorf("seal after the panic = %v after %v, want ErrRingStale at once", err, time.Since(start))
		}

		h.Clock.Advance(session.KeyOnDemandReloadEvery)

		if err := <-sealLater(t.Context(), ring, h.Clock.Now()); err != nil {
			t.Errorf("seal of a later caller = %v, want a seal", err)
		}
	})
}

// TestStaleRingWaitHasALimit proves that a caller does not wait without end for a
// read that does not end at its own limit.
//
// Removal test: remove the limit of the wait.
func TestStaleRingWaitHasALimit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := sessionkeytest.NewRingHarness(t)
		ring, hold := slowRing(t, h, true)
		reader := sealLater(t.Context(), ring, h.Clock.Now())
		waiter := sealLater(t.Context(), ring, h.Clock.Now())

		<-time.After(session.KeyOnDemandReloadEvery)
		synctest.Wait()

		select {
		case err := <-waiter:
			if !errors.Is(err, session.ErrRingStale) {
				t.Errorf("seal during a read with no end = %v, want ErrRingStale", err)
			}
		default:
			t.Errorf("the seal still waits after %v", session.KeyOnDemandReloadEvery)
		}

		close(hold)

		if err := <-reader; err != nil {
			t.Errorf("seal of the caller that read = %v, want a seal", err)
		}
	})
}

// TestStaleRingKeepsTheReadOfALiveCaller proves that a caller whose context
// ended does not use the one read of the interval.
//
// Removal test: remove the check of the context before the read.
func TestStaleRingKeepsTheReadOfALiveCaller(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	h.Clock.Advance(session.RingStaleAfter + time.Minute)

	before := h.Store.Lists()
	gone, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := h.Ring.Sealer().SealAccess(gone, access(h.Clock.Now())); !errors.Is(err, session.ErrRingStale) {
		t.Errorf("seal with an ended context = %v, want ErrRingStale", err)
	}

	if got := h.Store.Lists() - before; got != 0 {
		t.Errorf("store reads of an ended caller = %d, want 0", got)
	}

	if _, err := h.Ring.Sealer().SealAccess(t.Context(), access(h.Clock.Now())); err != nil {
		t.Errorf("seal of the next caller = %v, want a reload and a seal", err)
	}
}

// TestStaleRingReadsAfterTheClockWentBack proves that a clock that goes back
// does not stop the reads of a stale ring until it passes the last read again.
//
// Removal test: remove the compare with the last read, and the ring stays stale.
func TestStaleRingReadsAfterTheClockWentBack(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	h.Clock.Advance(session.RingStaleAfter + time.Hour)
	h.Store.SetFailList(true)

	if _, err := h.Ring.Sealer().SealAccess(t.Context(), access(h.Clock.Now())); !errors.Is(err, session.ErrRingStale) {
		t.Fatalf("seal on a stale ring with a failed store = %v, want ErrRingStale", err)
	}

	h.Store.SetFailList(false)
	h.Clock.Advance(-time.Minute)

	if _, err := h.Ring.Sealer().SealAccess(t.Context(), access(h.Clock.Now())); err != nil {
		t.Errorf("seal after the clock went back = %v, want a reload and a seal", err)
	}
}

// TestStaleRingReloadDropsARemovedKey proves that the reload of a stale ring
// takes the keys of the store as they are now: a key that the store no
// longer holds does not open a value after the reload.
func TestStaleRingReloadDropsARemovedKey(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)

	v, err := h.Ring.Sealer().SealAccess(t.Context(), access(h.Clock.Now()))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}

	h.Store.Empty()
	h.Clock.Advance(session.RingStaleAfter + time.Minute)

	_, err = h.Ring.Sealer().OpenAccess(t.Context(), v, h.Clock.Now().Add(-time.Minute))
	if !errors.Is(err, session.ErrCookieKeyUnknown) {
		t.Fatalf("open with a key that the store no longer holds = %v, want ErrCookieKeyUnknown", err)
	}
}
