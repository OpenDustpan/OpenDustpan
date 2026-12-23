package turngate_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/turngate"
)

// enter takes a place that must be free.
func enter(t *testing.T, g *turngate.Gate, key string) func() {
	t.Helper()

	leave, err := g.Enter(t.Context(), key)
	if err != nil {
		t.Fatalf("enter %s: %v", key, err)
	}

	return leave
}

// TestSourcesTakeTurns queues four calls of one source and then one call of
// another source. The other source gets the second free place.
func TestSourcesTakeTurns(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		g := turngate.New(1, turngate.NoLimit)
		leave := enter(t, g, "first")

		var (
			mu    sync.Mutex
			order []string
			done  sync.WaitGroup
		)

		for _, key := range []string{"flood", "flood", "flood", "flood", "person"} {
			done.Go(func() {
				out, err := g.Enter(t.Context(), key)
				if err != nil {
					t.Errorf("enter %s: %v", key, err)

					return
				}

				mu.Lock()
				order = append(order, key)
				mu.Unlock()
				out()
			})
			synctest.Wait()
		}

		if n := g.Waiting(); n != 5 {
			t.Fatalf("waiting = %d, want 5", n)
		}

		leave()
		done.Wait()

		if want := []string{"flood", "person", "flood", "flood", "flood"}; !slices.Equal(order, want) {
			t.Fatalf("order = %v, want %v", order, want)
		}
	})
}

// TestLimitOfOneSource proves that a source at its limit waits, that another
// source does not, and that a place that comes back goes to the waiter.
func TestLimitOfOneSource(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		g := turngate.New(turngate.NoLimit, 2)
		first := enter(t, g, "a")
		defer enter(t, g, "a")()

		var got atomic.Bool

		var done sync.WaitGroup

		done.Go(func() {
			leave, err := g.Enter(t.Context(), "a")
			if err != nil {
				t.Errorf("enter: %v", err)

				return
			}

			got.Store(true)
			leave()
		})
		synctest.Wait()

		if got.Load() {
			t.Fatal("a third call of one source got a place, want a wait")
		}

		enter(t, g, "b")()

		if got.Load() {
			t.Fatal("the place of another source went to the waiter")
		}

		first()
		first()
		done.Wait()

		if !got.Load() {
			t.Fatal("the waiter got no place")
		}

		// The second call of first gave no place back: one place of the source is
		// taken, one is free, and the next call waits.
		defer enter(t, g, "a")()

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		if _, err := g.Enter(ctx, "a"); !errors.Is(err, turngate.ErrWaitEnded) {
			t.Fatalf("a call over the limit = %v, want ErrWaitEnded", err)
		}
	})
}

// TestWaitEnds proves that the context ends a wait, that the place is not lost,
// and that a call with an ended context takes a free place but never waits.
func TestWaitEnds(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		g := turngate.New(1, turngate.NoLimit)
		leave := enter(t, g, "a")

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		begin := time.Now()

		if _, err := g.Enter(ctx, "b"); !errors.Is(err, turngate.ErrWaitEnded) ||
			!errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("enter = %v, want the end of the wait", err)
		}

		if waited := time.Since(begin); waited != 5*time.Second {
			t.Fatalf("waited %s, want 5s", waited)
		}

		if n := g.Waiting(); n != 0 {
			t.Fatalf("waiting = %d, want 0", n)
		}

		if _, err := g.Enter(ctx, "b"); !errors.Is(err, turngate.ErrWaitEnded) {
			t.Fatalf("enter with an ended context = %v, want the end of the wait", err)
		}

		leave()

		out, err := g.Enter(ctx, "b")
		if err != nil {
			t.Fatalf("enter a free place with an ended context: %v", err)
		}

		out()
		enter(t, g, "b")()
	})
}

// TestPlacesHoldUnderLoad runs many calls of many sources, some of which give
// up, and proves that no more than the places run at the same time and that
// every place comes back.
func TestPlacesHoldUnderLoad(t *testing.T) {
	t.Parallel()

	const places, perSource, calls = 3, 2, 600

	g := turngate.New(places, perSource)

	var (
		total atomic.Int64
		each  [5]atomic.Int64
		done  sync.WaitGroup
	)

	for i := range calls {
		done.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), time.Duration(1+i%7)*time.Millisecond)
			defer cancel()

			leave, err := g.Enter(ctx, string(rune('a'+i%len(each))))
			if err != nil {
				return
			}
			defer leave()

			if n := total.Add(1); n > places {
				t.Errorf("%d calls at the same time, want at most %d", n, places)
			}

			if n := each[i%len(each)].Add(1); n > perSource {
				t.Errorf("%d calls of one source, want at most %d", n, perSource)
			}

			runtime.Gosched()
			each[i%len(each)].Add(-1)
			total.Add(-1)
		})
	}

	done.Wait()

	if n := g.Waiting(); n != 0 {
		t.Fatalf("waiting = %d, want 0", n)
	}

	leaves := make([]func(), 0, places)
	for _, key := range []string{"x", "y", "z"} {
		leaves = append(leaves, enter(t, g, key))
	}

	for _, leave := range leaves {
		leave()
	}
}

// TestSourcesAreForgotten takes and gives back a place for many sources, and
// gives up a wait. The gate keeps none of them, so a caller with many addresses
// cannot fill its memory.
func TestSourcesAreForgotten(t *testing.T) {
	t.Parallel()

	g := turngate.New(1, 1)

	for n := range 1000 {
		enter(t, g, strconv.Itoa(n))()
	}

	leave := enter(t, g, "first")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := g.Enter(ctx, "late"); !errors.Is(err, turngate.ErrWaitEnded) {
		t.Fatalf("enter = %v, want ErrWaitEnded", err)
	}

	leave()

	if n := g.Sources(); n != 0 {
		t.Fatalf("sources = %d, want 0", n)
	}
}
