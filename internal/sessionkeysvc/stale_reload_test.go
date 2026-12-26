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

// slowKeyStore is a key store whose list waits while hold is not nil.
type slowKeyStore struct {
	*sessionkeytest.MemKeyStore

	mu   sync.Mutex
	hold chan struct{}
}

func (s *slowKeyStore) ListKeys(ctx context.Context) ([]session.WrappedKey, error) {
	s.mu.Lock()
	hold := s.hold
	s.mu.Unlock()

	if hold != nil {
		<-hold
	}

	keys, err := s.MemKeyStore.ListKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the keys: %w", err)
	}

	return keys, nil
}

// slowRing returns a stale ring over the store of h, whose next read waits
// until the caller closes the channel.
func slowRing(t *testing.T, h sessionkeytest.RingHarness) (*sessionkeysvc.Ring, chan struct{}) {
	t.Helper()

	store := &slowKeyStore{MemKeyStore: h.Store, mu: sync.Mutex{}, hold: nil}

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

// TestStaleRingWaitsForTheReload proves that a caller that comes while another
// caller reads a stale ring waits and gets its key. A caller whose context ends
// first is refused, and the read of the other caller goes on.
//
// Removal test: return with no wait when another caller reads the ring.
func TestStaleRingWaitsForTheReload(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		h := sessionkeytest.NewRingHarness(t)
		ring, hold := slowRing(t, h)

		seal := func(ctx context.Context) <-chan error {
			done := make(chan error, 1)

			go func() {
				_, err := ring.Sealer().SealAccess(ctx, access(h.Clock.Now()))
				done <- err
			}()

			synctest.Wait()

			return done
		}

		short, cancel := context.WithCancel(t.Context())
		first, second, ended := seal(t.Context()), seal(t.Context()), seal(short)

		cancel()

		if err := <-ended; !errors.Is(err, session.ErrRingStale) {
			t.Errorf("seal whose context ended = %v, want ErrRingStale", err)
		}

		close(hold)

		for name, done := range map[string]<-chan error{"first": first, "second": second} {
			if err := <-done; err != nil {
				t.Errorf("%s seal on a stale ring = %v, want a wait and a seal", name, err)
			}
		}
	})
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
