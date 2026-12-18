package refusal_test

import (
	"bytes"
	"context"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The bounds of the back-off, as the code states them. They are unexported, so
// the tests state the numbers that the code holds.
const (
	pauseAfter = 3
	basePause  = time.Second
	maxPause   = 15 * time.Second
)

// backoffClock is a clock that a test moves. The limiter and the Recorder read
// it, so no test sleeps.
type backoffClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *backoffClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.at
}

func (c *backoffClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.at = c.at.Add(d)
}

// countingStore counts the appends that reach the store.
type countingStore struct {
	*fakeStore

	appends int
}

func (s *countingStore) Append(ctx context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	s.appends++

	return s.fakeStore.Append(ctx, fence, e)
}

// backoffRig is a Recorder over a counting store, with a clock that a test
// moves and a log that a test reads.
type backoffRig struct {
	t        *testing.T
	store    *countingStore
	rec      *refusal.Recorder
	clock    *backoffClock
	log      *bytes.Buffer
	failures int
}

func newBackoffRig(t *testing.T, window time.Duration) *backoffRig {
	t.Helper()

	rig := &backoffRig{
		t:     t,
		store: &countingStore{fakeStore: newFakeStore(errDiskFull), appends: 0},
		clock: &backoffClock{mu: sync.Mutex{}, at: time.Date(2031, time.March, 4, 5, 6, 7, 0, time.UTC)},
		log:   new(bytes.Buffer), rec: nil, failures: 0,
	}

	lim := denylimit.New(denylimit.Config{
		Window: window, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: rig.clock.now,
	})

	rec, err := refusal.New(fakeAuthorizer{err: identity.ErrDenied}, rig.store, fakeNamespaces{},
		slog.New(slog.NewTextHandler(rig.log, nil)), func() { rig.failures++ })
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	rig.rec = rec.WithLimiter(lim).WithClock(rig.clock.now)

	return rig
}

// refuse sends one refusal of who.
func (r *backoffRig) refuse(who string) {
	r.t.Helper()

	deny(r.t, r.rec, request(r.t, "/api/x"), person(who), identity.NamespaceObject("team"))
}

// trip sends refusals of distinct people until the store sees pauseAfter
// appends, and checks that the next refusal reaches no append.
func (r *backoffRig) trip() {
	r.t.Helper()

	for i := range pauseAfter {
		r.refuse("trip-" + strconv.Itoa(i))
	}

	before := r.store.appends
	r.refuse("after-trip")

	if r.store.appends != before {
		r.t.Fatalf("a refusal inside the pause reached the store: %d appends, want %d", r.store.appends, before)
	}
}

// TestRepeatedFailuresPauseAppends proves that the appends of a recorder stop
// after pauseAfter failures in a row, and that the answer to the caller is
// still a refusal.
func TestRepeatedFailuresPauseAppends(t *testing.T) {
	t.Parallel()

	rig := newBackoffRig(t, time.Hour)

	for i := range 40 {
		rig.refuse("person-" + strconv.Itoa(i))
	}

	if rig.store.appends != pauseAfter {
		t.Fatalf("appends = %d for 40 refusals, want %d: the pause did not start", rig.store.appends, pauseAfter)
	}

	if rig.failures != pauseAfter {
		t.Fatalf("counted %d failures, want %d: a paused append is not a failed append", rig.failures, pauseAfter)
	}
}

// TestPauseKeepsCountingEveryRefusal proves that no refusal leaves the count:
// the refusals of a paused recorder go back to the limiter, and the first entry
// after the pause carries all of them.
func TestPauseKeepsCountingEveryRefusal(t *testing.T) {
	t.Parallel()

	const refusals = 10

	rig := newBackoffRig(t, time.Hour)

	for range refusals {
		rig.refuse("bo@example.com")
	}

	rig.store.failWith = nil
	rig.clock.advance(basePause)
	rig.refuse("bo@example.com")

	if len(rig.store.entries) != 1 {
		t.Fatalf("entries = %d after the pause, want 1", len(rig.store.entries))
	}

	want := strconv.Itoa(refusals) + " further refusals"
	if got := rig.store.entries[0].Reason; !strings.Contains(got, want) {
		t.Fatalf("reason = %q, want it to hold %q", got, want)
	}
}

// TestPauseGrowsTwofoldToTheCap proves that a failed probe doubles the pause up
// to maxPause, and that one append goes through at the end of each pause.
func TestPauseGrowsTwofoldToTheCap(t *testing.T) {
	t.Parallel()

	rig := newBackoffRig(t, time.Hour)
	rig.trip()

	pause := basePause

	for range 6 {
		// One step before the end of the pause, no append.
		rig.clock.advance(pause - time.Millisecond)

		before := rig.store.appends
		rig.refuse("early")

		if rig.store.appends != before {
			t.Fatalf("an append ran %v into a pause of %v", pause-time.Millisecond, pause)
		}

		// At the end of the pause, exactly one probe.
		rig.clock.advance(time.Millisecond)
		rig.refuse("probe-a")
		rig.refuse("probe-b")

		if rig.store.appends != before+1 {
			t.Fatalf("appends = %d at the end of a pause of %v, want %d", rig.store.appends, pause, before+1)
		}

		pause = min(pause*2, maxPause)
	}

	if pause != maxPause {
		t.Fatalf("pause after 6 failed probes = %v, want the cap %v", pause, maxPause)
	}
}

// TestSuccessfulProbeEndsTheBackoff proves that an append that works clears the
// failure count, so a later failure starts no pause until pauseAfter failures in
// a row.
func TestSuccessfulProbeEndsTheBackoff(t *testing.T) {
	t.Parallel()

	rig := newBackoffRig(t, time.Hour)
	rig.trip()

	rig.store.failWith = nil
	rig.clock.advance(basePause)
	rig.refuse("probe")

	rig.store.failWith = errDiskFull
	before := rig.store.appends

	for i := range pauseAfter - 1 {
		rig.refuse("again-" + strconv.Itoa(i))
	}

	if rig.store.appends != before+pauseAfter-1 {
		t.Fatalf("appends = %d after %d failures, want %d: the failure count was not cleared",
			rig.store.appends, pauseAfter-1, before+pauseAfter-1)
	}
}

// TestPauseWritesOneLine proves that a pause writes one log line and not one
// line for each refusal.
func TestPauseWritesOneLine(t *testing.T) {
	t.Parallel()

	rig := newBackoffRig(t, time.Hour)

	for i := range 50 {
		rig.refuse("person-" + strconv.Itoa(i))
	}

	lines := strings.Split(strings.TrimSpace(rig.log.String()), "\n")
	paused := 0

	for _, l := range lines {
		if strings.Contains(l, "paused") {
			paused++
		}
	}

	if paused != 1 || len(lines) != pauseAfter {
		t.Fatalf("%d lines with %d pause lines for 50 refusals, want %d and 1:\n%s",
			len(lines), paused, pauseAfter, rig.log.String())
	}

	if strings.Contains(rig.log.String(), errDiskFull.Error()) {
		t.Fatalf("the pause line holds the text of the error:\n%s", rig.log.String())
	}
}

// TestPauseHoldsTheCountsOfEndedWindows proves that the count of a window that
// ends during a pause is held, and written when an append works again.
func TestPauseHoldsTheCountsOfEndedWindows(t *testing.T) {
	t.Parallel()

	const window = 500 * time.Millisecond

	rig := newBackoffRig(t, window)
	rig.store.failWith = nil

	// Two refusals of one key: one entry and one count that no entry carries.
	rig.refuse("a@example.com")
	rig.refuse("a@example.com")

	rig.store.failWith = errDiskFull
	rig.trip()

	// The window of the first key ends, and the pause is still on.
	rig.clock.advance(window + time.Millisecond)
	rig.refuse("later")

	rig.store.failWith = nil
	rig.clock.advance(basePause)
	rig.refuse("probe")

	for i := range rig.store.entries {
		e := &rig.store.entries[i]
		if e.Subject == "a@example.com" && strings.Contains(e.Reason, "1 further refusals in the last window") {
			return
		}
	}

	t.Fatalf("no entry carries the count of the window that ended in the pause; entries: %d", len(rig.store.entries))
}

// gatedStore is a store whose appends wait for the test. It tells the test when
// an append starts, and it fails each append.
type gatedStore struct {
	*fakeStore

	started chan struct{}
	release chan struct{}
	mu      sync.Mutex
	appends int
}

func (s *gatedStore) Append(context.Context, namespace.Fence, audit.Entry) (audit.Entry, error) {
	s.mu.Lock()
	s.appends++
	s.mu.Unlock()

	s.started <- struct{}{}

	<-s.release

	return audit.Entry{}, errDiskFull
}

func (s *gatedStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.appends
}

// TestOneProbeAtTheEndOfAPause proves that one caller probes the store at the
// end of a pause, and that a second caller during the probe makes no append.
func TestOneProbeAtTheEndOfAPause(t *testing.T) {
	t.Parallel()

	store := &gatedStore{
		fakeStore: newFakeStore(errDiskFull), started: make(chan struct{}), release: make(chan struct{}),
		mu: sync.Mutex{}, appends: 0,
	}
	clock := &backoffClock{mu: sync.Mutex{}, at: time.Date(2031, time.March, 4, 5, 6, 7, 0, time.UTC)}
	failures := 0

	rec, err := refusal.New(fakeAuthorizer{err: identity.ErrDenied}, store, fakeNamespaces{},
		slog.New(slog.DiscardHandler), func() { failures++ })
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	rec = rec.WithClock(clock.now)

	// Each append of the trip starts, then fails when the test releases it.
	go func() {
		for range pauseAfter {
			<-store.started
			store.release <- struct{}{}
		}
	}()

	for i := range pauseAfter {
		deny(t, rec, request(t, "/api/x"), person("trip-"+strconv.Itoa(i)), identity.NamespaceObject("team"))
	}

	clock.advance(basePause)

	done := make(chan error, 1)

	go func() {
		done <- rec.Authorize(context.WithoutCancel(t.Context()), request(t, "/api/x"), person("probe"),
			identity.ActionUnitWrite, identity.NamespaceObject("team"))
	}()

	<-store.started

	// The probe is in the store. A second refusal makes no append.
	deny(t, rec, request(t, "/api/x"), person("second"), identity.NamespaceObject("team"))

	if got := store.count(); got != pauseAfter+1 {
		t.Fatalf("appends = %d during the probe, want %d", got, pauseAfter+1)
	}

	store.release <- struct{}{}

	if err := <-done; err == nil {
		t.Fatal("a failed probe turned a refusal into a success")
	}
}
