package denylimit_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
)

// TestHoldReturnsTheCountsInTheNextSweep proves that a count that a caller gives
// back with Hold comes back in the flush of a later call, and only once.
func TestHoldReturnsTheCountsInTheNextSweep(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := denylimit.New(
		denylimit.Config{Window: time.Minute, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: c.now},
	)

	l.Hold([]denylimit.Pending{{Key: key("a"), Suppressed: 4, Overflow: false, Network: "", First: ""}})

	d := l.Allow(key("b"))
	if len(d.Flush) != 1 || d.Flush[0].Key != key("a") || d.Flush[0].Suppressed != 4 {
		t.Fatalf("flush = %+v, want the held count 4 of a", d.Flush)
	}

	c.advance(time.Minute)

	if d := l.Allow(key("c")); len(d.Flush) != 0 {
		t.Fatalf("flush = %+v, want nothing: a held count came back twice", d.Flush)
	}
}

// TestDrainReturnsHeldCounts proves that the drain at shutdown writes the counts
// that a caller gave back, so a count is not lost at shutdown.
func TestDrainReturnsHeldCounts(t *testing.T) {
	t.Parallel()

	l := denylimit.New(denylimit.Config{Window: time.Minute, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: nil})

	l.Hold([]denylimit.Pending{
		{Key: key("a"), Suppressed: 2, Overflow: false, Network: "", First: ""},
		{
			Key:        denylimit.Key{Principal: "", Action: "", Kind: "", Scope: ""},
			Suppressed: 3,
			Overflow:   true,
			Network:    "",
			First:      "",
		},
	})

	total := 0
	for _, p := range l.Drain() {
		total += p.Suppressed
	}

	if total != 5 {
		t.Fatalf("drain carries %d denials, want 5", total)
	}

	if got := l.Drain(); len(got) != 0 {
		t.Fatalf("second drain = %+v, want nothing", got)
	}
}

// TestHoldIsBounded proves that Hold keeps at most MaxKeys items, and that the
// denials of the items beyond the bound stay in one overflow count.
func TestHoldIsBounded(t *testing.T) {
	t.Parallel()

	const maxKeys = 4

	l := denylimit.New(
		denylimit.Config{Window: time.Minute, MaxKeys: maxKeys, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: nil},
	)

	for i := range 3 * maxKeys {
		l.Hold(
			[]denylimit.Pending{
				{Key: key(string(rune('a' + i))), Suppressed: 1, Overflow: false, Network: "", First: ""},
			},
		)
	}

	items, total, overflow := 0, 0, 0

	for _, p := range l.Drain() {
		total += p.Suppressed
		if p.Overflow {
			overflow += p.Suppressed

			continue
		}

		items++
	}

	if items != maxKeys || overflow != 2*maxKeys || total != 3*maxKeys {
		t.Fatalf(
			"items %d, overflow %d, total %d; want %d, %d, %d",
			items,
			overflow,
			total,
			maxKeys,
			2*maxKeys,
			3*maxKeys,
		)
	}
}
