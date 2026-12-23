package turngate_test

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/turngate"
)

// take takes a call of key, which must pass.
func take(t *testing.T, c *turngate.Cap, key string) func() {
	t.Helper()

	end, ok := c.Take(key)
	if !ok {
		t.Fatalf("a call of %s was refused", key)
	}

	return end
}

// TestCapBounds fills the bound of one source and then the bound of all. An end
// that runs again gives back one call only.
func TestCapBounds(t *testing.T) {
	t.Parallel()

	c := turngate.NewCap(2, 3)
	end := take(t, c, "a")
	take(t, c, "a")

	if _, ok := c.Take("a"); ok {
		t.Fatal("a third call of one source passed")
	}

	take(t, c, "b")

	if _, ok := c.Take("c"); ok {
		t.Fatal("a fourth call of all passed")
	}

	end()
	end()

	take(t, c, "c")

	if _, ok := c.Take("d"); ok {
		t.Fatal("an end that ran two times gave two calls back")
	}
}

// TestCapHoldsUnderLoad takes calls from many goroutines. No more than the bound
// pass at one time, and at the end the cap remembers no source.
func TestCapHoldsUnderLoad(t *testing.T) {
	t.Parallel()

	const all = 8

	var (
		c    = turngate.NewCap(3, all)
		now  atomic.Int64
		done sync.WaitGroup
	)

	for n := range 64 {
		done.Go(func() {
			for range 200 {
				end, ok := c.Take(strconv.Itoa(n % 4))
				if !ok {
					continue
				}

				if now.Add(1) > all {
					t.Error("more calls than the bound")
				}

				now.Add(-1)
				end()
			}
		})
	}

	done.Wait()

	if n := c.Sources(); n != 0 {
		t.Fatalf("sources = %d, want 0", n)
	}
}
