package share_test

import (
	"errors"
	"math"
	"strconv"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/share"
)

func take(t *testing.T, g *share.Gate, owner string, n int64) *share.Hold {
	t.Helper()

	h, err := g.Take(share.Person(owner), n)
	if err != nil {
		t.Fatalf("Take(%q, %d): %v", owner, n, err)
	}

	return h
}

func refused(t *testing.T, g *share.Gate, owner string, n int64, want error) {
	t.Helper()

	used := g.Used()
	if h, err := g.Take(share.Person(owner), n); !errors.Is(err, want) || h != nil {
		t.Errorf("Take(%q, %d) = %v, %v, want %v", owner, n, h, err, want)
	}

	if g.Used() != used {
		t.Errorf("a refused hold changed the used units from %d to %d", used, g.Used())
	}
}

// TestOwnerLeavesRoom proves that one owner cannot take the units of the others.
func TestOwnerLeavesRoom(t *testing.T) {
	t.Parallel()

	g := share.New(10, 5)
	take(t, g, "a", 3)
	take(t, g, "a", 2)
	refused(t, g, "a", 1, share.ErrOwnerFull)
	take(t, g, "b", 5)
	refused(t, g, "c", 1, share.ErrFull)
}

// TestOnlyHoldMayBeLarger proves that one large hold runs, and that its owner gets
// nothing more next to it.
func TestOnlyHoldMayBeLarger(t *testing.T) {
	t.Parallel()

	g := share.New(10, 5)
	h := take(t, g, "a", 6)

	if err := h.Grow(2); err != nil {
		t.Fatalf("grow the only hold: %v", err)
	}

	refused(t, g, "a", 0, share.ErrOwnerFull)
	refused(t, g, "b", 3, share.ErrFull)
	take(t, g, "b", 2)

	if err := h.Grow(1); !errors.Is(err, share.ErrFull) {
		t.Errorf("grow above the total = %v, want ErrFull", err)
	}
}

// TestServerIsNoPerson proves that no subject can use the part of the server.
func TestServerIsNoPerson(t *testing.T) {
	t.Parallel()

	g := share.New(10, 5)
	take(t, g, "policy", 5)

	if _, err := g.Take(share.Server("policy"), 5); err != nil {
		t.Errorf("work of the server with the name of a person: %v", err)
	}

	for _, none := range []share.Owner{share.Server(""), {}} {
		if _, err := g.Take(none, 0); !errors.Is(err, share.ErrNoOwner) {
			t.Errorf("Take(%v) = %v, want ErrNoOwner", none, err)
		}
	}
}

func TestGrowKeepsThePart(t *testing.T) {
	t.Parallel()

	g := share.New(10, 5)
	first, second := take(t, g, "a", 2), take(t, g, "a", 2)

	if err := second.Grow(2); !errors.Is(err, share.ErrOwnerFull) || second.Size() != 2 || g.Used() != 4 {
		t.Errorf("grow = %v, size %d, used %d, want ErrOwnerFull and no change", err, second.Size(), g.Used())
	}

	first.Release()

	if err := second.Grow(8); err != nil || g.Used() != 10 {
		t.Errorf("grow of the only hold = %v, used %d, want 10", err, g.Used())
	}
}

func TestHostileAmounts(t *testing.T) {
	t.Parallel()

	g := share.New(10, 5)
	refused(t, g, "", 1, share.ErrNoOwner)
	refused(t, g, "a", -1, share.ErrAmount)
	refused(t, g, "a", math.MaxInt64, share.ErrFull)

	h := take(t, g, "a", 1)

	for n, want := range map[int64]error{
		-1: share.ErrAmount, math.MinInt64: share.ErrAmount, math.MaxInt64: share.ErrFull,
	} {
		if err := h.Grow(n); !errors.Is(err, want) || g.Used() != 1 {
			t.Errorf("Grow(%d) = %v, used %d, want %v and 1", n, err, g.Used(), want)
		}
	}

	take(t, g, "a", 1)
	refused(t, g, "a", math.MaxInt64, share.ErrOwnerFull)
}

func TestShrink(t *testing.T) {
	t.Parallel()

	g := share.New(10, 5)
	h := take(t, g, "a", 5)

	for n, want := range map[int64]error{-1: share.ErrAmount, math.MinInt64: share.ErrAmount, 6: share.ErrAmount} {
		if err := h.Shrink(n); !errors.Is(err, want) || g.Used() != 5 {
			t.Errorf("Shrink(%d) = %v, used %d, want %v and 5", n, err, g.Used(), want)
		}
	}

	if err := h.Shrink(3); err != nil || h.Size() != 2 || g.Used() != 2 {
		t.Errorf("Shrink(3) = %v, size %d, used %d, want 2 and 2", err, h.Size(), g.Used())
	}

	// The part of the owner is free again too.
	take(t, g, "a", 3)
	refused(t, g, "a", 1, share.ErrOwnerFull)
	h.Release()

	if err := h.Shrink(0); !errors.Is(err, share.ErrReleased) || g.Used() != 3 {
		t.Errorf("shrink after the release = %v, used %d, want ErrReleased and 3", err, g.Used())
	}
}

func TestReleaseOnce(t *testing.T) {
	t.Parallel()

	g := share.New(10, 5)
	h, other := take(t, g, "a", 3), take(t, g, "a", 2)

	h.Release()
	h.Release()

	if g.Used() != 2 || h.Size() != 0 {
		t.Errorf("used %d, size %d, want 2 and 0", g.Used(), h.Size())
	}

	if err := h.Grow(1); !errors.Is(err, share.ErrReleased) || g.Used() != 2 {
		t.Errorf("grow after the release = %v, used %d", err, g.Used())
	}

	other.Release()

	if g.Used() != 0 {
		t.Errorf("used %d, want 0", g.Used())
	}
}

// TestConcurrentHolds proves the limits while many owners take, grow and release.
func TestConcurrentHolds(t *testing.T) {
	t.Parallel()

	const total, each = 100, 30

	g := share.New(total, each)

	var wg sync.WaitGroup

	for i := range 64 {
		wg.Go(func() {
			owner := strconv.Itoa(i % 4)

			for range 200 {
				h, err := g.Take(share.Person(owner), 7)
				if err != nil {
					continue
				}

				_ = h.Grow(5) == nil

				if used := g.Used(); used > total || used < 0 {
					t.Errorf("used = %d, want 0 to %d", used, total)
				}

				h.Release()
			}
		})
	}

	wg.Wait()

	if g.Used() != 0 {
		t.Errorf("used %d at the end, want 0", g.Used())
	}
}
