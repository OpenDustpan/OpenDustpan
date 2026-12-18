package sessionkeysvc_test

import (
	"errors"
	"testing"
	"time"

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
