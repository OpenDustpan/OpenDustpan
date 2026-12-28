package denylimit_test

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// clock is a settable clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.t = c.t.Add(d)
}

func newClock() *clock {
	return &clock{mu: sync.Mutex{}, t: time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)}
}

func key(principal string) denylimit.Key {
	return denylimit.Key{Principal: principal, Action: "unit:write", Kind: "unit", Scope: "team"}
}

func TestOneEntryForEachKeyAndWindow(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := denylimit.New(
		denylimit.Config{Window: time.Minute, MaxKeys: 0, MaxFlush: 0, Now: c.now, MaxKeysPerPrincipal: 0},
	)

	writes, suppressed := 0, 0

	for range 1000 {
		d := l.Allow(key("bo"))
		if d.Write {
			writes++
		} else {
			suppressed++
		}
	}

	if writes != 1 || suppressed != 999 {
		t.Fatalf("writes = %d, suppressed = %d, want 1 and 999", writes, suppressed)
	}

	// A second key has its own window.
	if d := l.Allow(key("ann")); !d.Write {
		t.Fatal("a second principal was suppressed by the first")
	}

	// The next window writes again and carries the count.
	c.advance(time.Minute)

	d := l.Allow(key("bo"))
	if !d.Write || d.Suppressed != 999 {
		t.Fatalf("next window = %+v, want a write with 999 suppressed", d)
	}
}

func TestQuietKeyIsFlushedByTheNextCall(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := denylimit.New(
		denylimit.Config{Window: time.Minute, MaxKeys: 0, MaxFlush: 0, Now: c.now, MaxKeysPerPrincipal: 0},
	)

	for range 11 {
		l.Allow(key("bo"))
	}

	c.advance(2 * time.Minute)

	d := l.Allow(key("ann"))
	if len(d.Flush) != 1 || d.Flush[0].Key != key("bo") || d.Flush[0].Suppressed != 10 {
		t.Fatalf("flush = %+v, want the 10 suppressed denials of bo", d.Flush)
	}

	if l.Len() != 1 {
		t.Fatalf("tracked keys = %d, want 1 after the flush", l.Len())
	}
}

func TestOverflowAggregatesAndStaysBounded(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := denylimit.New(
		denylimit.Config{Window: time.Minute, MaxKeys: 4, MaxFlush: 0, Now: c.now, MaxKeysPerPrincipal: 0},
	)

	count := overflowCount{written: 0, held: 0}

	for i := range 1000 {
		d := l.Allow(key(fmt.Sprintf("p%d", i)))

		count.add(d)

		if l.Len() > 4 {
			t.Fatalf("tracked keys = %d, want at most 4", l.Len())
		}
	}

	if count.written != 1 || count.held != 995 {
		t.Fatalf("aggregate writes = %d, suppressed = %d, want 1 and 995", count.written, count.held)
	}

	c.advance(time.Minute)

	d := l.Allow(key("late"))

	if !slices.ContainsFunc(d.Flush, func(p denylimit.Pending) bool { return p.Overflow && p.Suppressed == 995 }) {
		t.Fatalf("flush = %+v, want the aggregate with 995", d.Flush)
	}
}

func TestFlushIsBounded(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := denylimit.New(
		denylimit.Config{Window: time.Minute, MaxKeys: 100, MaxFlush: 3, Now: c.now, MaxKeysPerPrincipal: 0},
	)

	for i := range 50 {
		l.Allow(key(fmt.Sprintf("p%d", i)))
		l.Allow(key(fmt.Sprintf("p%d", i)))
	}

	c.advance(2 * time.Minute)

	total := 0

	for range 30 {
		d := l.Allow(key("probe"))
		if len(d.Flush) > 3 {
			t.Fatalf("flush has %d items, want at most 3", len(d.Flush))
		}

		total += len(d.Flush)
	}

	if total != 50 {
		t.Fatalf("flushed %d keys over the calls, want 50", total)
	}
}

func TestConcurrentUse(t *testing.T) {
	t.Parallel()

	l := denylimit.New(denylimit.Config{Window: time.Minute, MaxKeys: 8, MaxFlush: 0, Now: nil, MaxKeysPerPrincipal: 0})

	var wg sync.WaitGroup

	for g := range 8 {
		wg.Go(func() {
			for i := range 500 {
				l.Allow(key(fmt.Sprintf("p%d", (g*500+i)%20)))
			}
		})
	}

	wg.Wait()

	if l.Len() > 8 {
		t.Fatalf("tracked keys = %d, want at most 8", l.Len())
	}
}

// overflowCount counts the denials of the aggregate: those that wrote an entry
// and those that the limiter held back.
type overflowCount struct{ written, held int }

// add counts d when it belongs to the aggregate.
func (c *overflowCount) add(d denylimit.Decision) {
	switch {
	case d.Overflow && d.Write:
		c.written++
	case d.Overflow:
		c.held++
	default:
	}
}

func TestPerPrincipalBoundUsesTheAggregateKey(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := denylimit.New(
		denylimit.Config{Window: time.Minute, MaxKeys: 100, MaxFlush: 0, MaxKeysPerPrincipal: 3, Now: c.now},
	)

	writes := 0

	for i := range 50 {
		d := l.Allow(
			denylimit.Key{
				Principal: "bo",
				Action:    "unit:write",
				Kind:      "unit",
				Scope:     namespace.Name(fmt.Sprintf("ns%d", i)),
			},
		)
		if d.Write {
			writes++
		}
	}

	// Three keys of their own, and the first denial of the aggregate key.
	if writes != 4 || l.Len() != 4 {
		t.Fatalf("writes = %d and keys = %d, want 4 and 4", writes, l.Len())
	}

	if d := l.Allow(key("ann")); !d.Write || d.Overflow {
		t.Fatalf("decision of a second principal = %+v, want a write that is not an overflow", d)
	}

	c.advance(time.Minute)

	d := l.Allow(denylimit.Key{Principal: "bo", Action: "unit:write", Kind: "unit", Scope: "late"})
	if !d.Write || len(d.Flush) != 1 || d.Flush[0].Suppressed != 46 || d.Flush[0].Key.Principal != "bo" ||
		d.Flush[0].Key.Scope != denylimit.AggregateMark {
		t.Fatalf("first denial of the next window = %+v, want a write and the flush of 46 for bo", d)
	}
}

func TestDrainReturnsTheHeldCountsAndEmptiesTheLimiter(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := denylimit.New(
		denylimit.Config{Window: time.Minute, MaxKeys: 2, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: c.now},
	)

	for range 4 {
		l.Allow(key("bo"))
	}

	for range 3 {
		l.Allow(key("ann"))
	}

	// The table is full: this principal goes into the overflow aggregate.
	for range 3 {
		l.Allow(key("cy"))
	}

	got := l.Drain()

	total := 0

	for _, p := range got {
		total += p.Suppressed
	}

	// bo 3 held, ann 2 held, overflow 2 held.
	if len(got) != 3 || total != 7 {
		t.Fatalf("drain = %+v, want 3 items that hold 7 denials", got)
	}

	if l.Len() != 0 || len(l.Drain()) != 0 {
		t.Fatalf("limiter holds %d keys after drain, want 0", l.Len())
	}
}

// TestKeyKeepsItsWindow proves that a key keeps the window that it opened with,
// whichever call opened it.
func TestKeyKeepsItsWindow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		first  func(l *denylimit.Limiter, k denylimit.Key) denylimit.Decision
		second func(l *denylimit.Limiter, k denylimit.Key) denylimit.Decision
		// writesAfter is true when the key writes an entry 30 minutes later.
		writesAfter bool
	}{
		{
			name:        "Allow then AllowWindow(hour) keeps the window of the limiter",
			first:       func(l *denylimit.Limiter, k denylimit.Key) denylimit.Decision { return l.Allow(k) },
			second:      func(l *denylimit.Limiter, k denylimit.Key) denylimit.Decision { return l.AllowWindow(k, time.Hour) },
			writesAfter: true,
		},
		{
			name:        "AllowWindow(hour) then Allow keeps the hour",
			first:       func(l *denylimit.Limiter, k denylimit.Key) denylimit.Decision { return l.AllowWindow(k, time.Hour) },
			second:      func(l *denylimit.Limiter, k denylimit.Key) denylimit.Decision { return l.Allow(k) },
			writesAfter: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := newClock()
			l := denylimit.New(denylimit.Config{
				Window: time.Minute, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: c.now,
			})
			k := key("bo")

			if d := tc.first(l, k); !d.Write {
				t.Fatal("first denial: Write = false, want true")
			}

			if d := tc.second(l, k); d.Write {
				t.Fatal("second denial: Write = true, want false")
			}

			c.advance(30 * time.Minute)

			if d := tc.second(l, k); d.Write != tc.writesAfter {
				t.Fatalf("denial after 30 minutes: Write = %v, want %v", d.Write, tc.writesAfter)
			}
		})
	}
}

// TestAllowWindow proves that a key with its own window keeps that window, and
// that a key with no window keeps the window of the Limiter.
func TestAllowWindow(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := denylimit.New(denylimit.Config{
		Window: time.Minute, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: c.now,
	})

	long, short := key("long"), key("short")

	if d := l.AllowWindow(long, time.Hour); !d.Write {
		t.Fatal("first denial of the long key: Write = false, want true")
	}

	if d := l.AllowWindow(long, time.Hour); d.Write {
		t.Fatal("second denial of the long key: Write = true, want false")
	}

	if d := l.Allow(short); !d.Write {
		t.Fatal("first denial of the short key: Write = false, want true")
	}

	// Past the window of the Limiter, inside the hour.
	c.advance(30 * time.Minute)

	if d := l.Allow(short); !d.Write {
		t.Fatal("short key after its window: Write = false, want true")
	}

	d := l.AllowWindow(long, time.Hour)
	if d.Write {
		t.Fatal("long key inside its hour: Write = true, want false")
	}

	if len(d.Flush) != 0 {
		t.Fatalf("flush inside the hour = %+v, want none", d.Flush)
	}

	c.advance(31 * time.Minute)

	d = l.AllowWindow(long, time.Hour)
	if !d.Write || d.Suppressed != 2 {
		t.Fatalf("long key after the hour: Write = %v, Suppressed = %d, want true and 2", d.Write, d.Suppressed)
	}
}

// TestReleaseGivesTheWindowBack checks that a released write does not hide
// the next denial of its key, and that its count is not lost.
func TestReleaseGivesTheWindowBack(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := denylimit.New(
		denylimit.Config{Window: time.Minute, MaxKeys: 0, MaxFlush: 0, Now: c.now, MaxKeysPerPrincipal: 0},
	)

	first := l.Allow(key("bo"))
	if !first.Write {
		t.Fatal("the first denial did not write")
	}

	l.Release(key("bo"), first)

	d := l.Allow(key("bo"))
	if !d.Write || d.Suppressed != 1 {
		t.Fatalf("the denial after a release = %+v, want a write that carries the released denial", d)
	}

	if d := l.Allow(key("bo")); d.Write {
		t.Fatalf("a denial after the written one = %+v, want no write in the window", d)
	}

	// A decision that did not write gives nothing back.
	l.Release(
		key("bo"),
		denylimit.Decision{Write: false, Suppressed: 0, Overflow: false, Network: "", First: "", Flush: nil},
	)

	if d := l.Allow(key("bo")); d.Write {
		t.Fatalf("a denial after a release of no write = %+v, want no write", d)
	}
}

// TestReleaseOfTheOverflowAndTheAggregate checks a release of the aggregate
// of a principal and of the overflow of the table.
func TestReleaseOfTheOverflowAndTheAggregate(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := denylimit.New(
		denylimit.Config{Window: time.Minute, MaxKeys: 2, MaxFlush: 0, Now: c.now, MaxKeysPerPrincipal: 1},
	)

	if d := l.Allow(key("bo")); !d.Write {
		t.Fatal("the first key of bo did not write")
	}

	// bo is at its bound: a new key of bo goes to the aggregate of bo.
	other := denylimit.Key{Principal: "bo", Action: "unit:read", Kind: "unit", Scope: "team"}

	agg := l.Allow(other)
	if !agg.Write {
		t.Fatal("the aggregate of bo did not write")
	}

	l.Release(other, agg)

	if d := l.Allow(other); !d.Write || d.Suppressed != 1 {
		t.Fatalf("the aggregate after a release = %+v, want a write that carries 1", d)
	}

	// The table is full: a key of ann goes to the overflow.
	over := l.Allow(key("ann"))
	if !over.Write || !over.Overflow {
		t.Fatalf("the first overflow = %+v, want a write of the overflow", over)
	}

	l.Release(key("ann"), over)

	if d := l.Allow(key("ann")); !d.Write || !d.Overflow || d.Suppressed != 1 {
		t.Fatalf("the overflow after a release = %+v, want a write that carries 1", d)
	}
}

// jobLimiter returns a limiter with a bound of 4 keys for each principal and each
// job, and so of 16 keys for all jobs of a principal.
func jobLimiter(c *clock) *denylimit.Limiter {
	return denylimit.New(denylimit.Config{
		Window: time.Minute, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 4, Now: c.now,
	})
}

// floodJob sends n denials of the job, each with its own scope, and returns the
// number of entries.
func floodJob(l *denylimit.Limiter, job string, n int) int {
	written := 0

	for i := range n {
		k := key("bo")
		k.Scope = namespace.Name(fmt.Sprintf("scope-%d", i))

		if l.Allow(k.ForJob(job)).Write {
			written++
		}
	}

	return written
}

// TestAJobDoesNotUseTheRoomOfOthers proves that a job at its bound hides no denial of
// its principal and none of another job. Its later denials join one entry.
func TestAJobDoesNotUseTheRoomOfOthers(t *testing.T) {
	t.Parallel()

	l := jobLimiter(newClock())

	// One entry for each key inside the bound, and one for the aggregate.
	if got := floodJob(l, "job-a", 40); got != 5 {
		t.Errorf("entries of the hostile job = %d, want 5", got)
	}

	if got := floodJob(l, "job-b", 4); got != 4 {
		t.Errorf("entries of another job = %d, want 4", got)
	}

	if got := floodJob(l, "", 4); got != 4 {
		t.Errorf("entries of the principal = %d, want 4", got)
	}
}

// TestAllJobsOfAPrincipalHaveOneBound proves that many jobs of one principal cannot
// fill the table, and that they hide no denial of the principal.
func TestAllJobsOfAPrincipalHaveOneBound(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := jobLimiter(c)

	for i := range 100 {
		floodJob(l, fmt.Sprintf("job-%d", i), 10)
	}

	// 16 keys of the jobs, and the aggregate key of the principal.
	if got := l.Len(); got != 17 {
		t.Errorf("keys of the jobs of one principal = %d, want 17", got)
	}

	if got := floodJob(l, "", 4); got != 4 {
		t.Errorf("entries of the principal = %d, want 4", got)
	}

	// The room is free again after the window.
	c.advance(2 * time.Minute)
	l.Allow(key("ada"))
	c.advance(2 * time.Minute)
	l.Allow(key("ada"))

	if got := floodJob(l, "job-new", 4); got != 4 {
		t.Errorf("entries of a new job after the window = %d, want 4", got)
	}
}

// TestTheAggregateOfAJobNamesTheJob proves that the count of the denials beyond the
// bound of a job goes out with this job, also after a release.
func TestTheAggregateOfAJobNamesTheJob(t *testing.T) {
	t.Parallel()

	l := jobLimiter(newClock())
	floodJob(l, "job-a", 4)

	extra := key("bo")
	extra.Scope = "extra"
	extra = extra.ForJob("job-a")

	d := l.Allow(extra)
	if !d.Write {
		t.Fatalf("first denial beyond the bound = %+v, want a write", d)
	}

	l.Release(extra, d)

	pending := l.Drain()
	if len(pending) != 1 || pending[0].Key.Job() != "job-a" || pending[0].Key.Principal != "bo" ||
		pending[0].Suppressed != 1 {
		t.Fatalf("pending = %+v, want one count of bo in job-a", pending)
	}
}

// TestReleaseOfAJobInTheAggregateOfItsPrincipal proves that a write of a job that
// joined the aggregate key of its principal goes back to that key.
func TestReleaseOfAJobInTheAggregateOfItsPrincipal(t *testing.T) {
	t.Parallel()

	l := jobLimiter(newClock())

	for i := range 4 {
		floodJob(l, fmt.Sprintf("job-%d", i), 4)
	}

	late := key("bo").ForJob("job-late")

	d := l.Allow(late)
	if !d.Write {
		t.Fatalf("first denial beyond the bound of all jobs = %+v, want a write", d)
	}

	l.Release(late, d)

	pending := l.Drain()
	if len(pending) != 1 || pending[0].Key.Job() != "" || pending[0].Key.Principal != "bo" ||
		pending[0].Suppressed != 1 {
		t.Fatalf("pending = %+v, want one count of bo with no job", pending)
	}
}
