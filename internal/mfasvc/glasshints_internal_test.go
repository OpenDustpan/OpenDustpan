package mfasvc

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

var errListDown = errors.New("list down")

// idsOf returns a read of a load that gives the credential IDs ids.
func idsOf(ids ...string) func() ([][]byte, error) {
	return func() ([][]byte, error) {
		out := make([][]byte, 0, len(ids))
		for _, id := range ids {
			out = append(out, []byte(id))
		}

		return out, nil
	}
}

// TestGlassHintsLoad loads two times and then fails. A passkey that stays known
// keeps its queue, one that left is forgotten, one that came during a load stays,
// and a failed load changes nothing.
func TestGlassHintsLoad(t *testing.T) {
	t.Parallel()

	g := newGlassHints()
	if err := g.load(idsOf("old", "stays")); err != nil {
		t.Fatalf("first load: %v", err)
	}

	stays := g.queueOf([]byte("stays"))

	err := g.load(func() ([][]byte, error) {
		g.add([]byte("new"))

		return idsOf("stays")()
	})
	if err != nil {
		t.Fatalf("second load: %v", err)
	}

	check := func(when string) {
		if g.queueOf([]byte("old")) != nil || g.queueOf([]byte("new")) == nil ||
			stays == nil || g.queueOf([]byte("stays")) != stays {
			t.Fatalf("%s: want new and the same queue of stays, and not old", when)
		}
	}

	check("after the second load")

	if err := g.load(func() ([][]byte, error) { return nil, errListDown }); !errors.Is(err, errListDown) {
		t.Fatalf("failed load = %v, want its error", err)
	}

	check("after the failed load")
}

// TestGlassHintsLoadsTakeTurns runs several loads at the same time. One read runs at a
// time, and a passkey that comes during a read stays known. The test uses the real
// clock, because a wait for a mutex stops the clock of synctest.
func TestGlassHintsLoadsTakeTurns(t *testing.T) {
	t.Parallel()

	g := newGlassHints()

	var (
		loads   sync.WaitGroup
		running atomic.Int32
	)

	for range 4 {
		loads.Go(func() {
			err := g.load(func() ([][]byte, error) {
				if now := running.Add(1); now != 1 {
					t.Errorf("%d reads run at the same time, want 1", now)
				}
				defer running.Add(-1)

				<-time.NewTimer(20 * time.Millisecond).C
				g.add([]byte("new"))

				return idsOf("glass")()
			})
			if err != nil {
				t.Errorf("load: %v", err)
			}
		})
	}

	loads.Wait()

	if g.queueOf([]byte("glass")) == nil || g.queueOf([]byte("new")) == nil {
		t.Error("a passkey is not known after the loads")
	}
}

// pagedPeople has more persons than one page. The last one is a break-glass
// account of a namespace. It fails while down is true.
type pagedPeople struct {
	onePerson

	lists int
	down  atomic.Bool
}

func (p *pagedPeople) ListPrincipals(
	_ context.Context, q principal.Query, kind principal.Kind, _ principal.Source,
) ([]principal.Principal, int64, error) {
	p.lists++

	if p.down.Load() {
		return nil, 0, errListDown
	}

	var out []principal.Principal

	for n := range principal.MaxLimit + 1 {
		var one principal.Principal

		one.Subject = strconv.Itoa(principal.MaxLimit + n)
		one.ID, one.Kind = "prn-"+one.Subject, principal.KindPerson
		one.BreakGlass = n == principal.MaxLimit

		if one.BreakGlass {
			one.Namespace = "acme"
		}

		if one.Subject > q.After && kind == one.Kind && len(out) < q.Limit &&
			(one.Namespace == "" || !q.InstallationOnly) {
			out = append(out, one)
		}
	}

	return out, 0, nil
}

// personKeys gives each person one passkey, whose credential ID is the ID of the
// person.
type personKeys struct {
	mfa.PasskeyStore
}

func (personKeys) Passkeys(_ context.Context, personID string) ([]mfa.Passkey, error) {
	var k mfa.Passkey

	k.CredentialID = []byte(personID)

	return []mfa.Passkey{k}, nil
}

// TestRunGlassHints loads at the start and each minute. It reads each page, and
// keeps only the break-glass accounts, those of a namespace included. A failed
// load leaves a log line with no credential ID and keeps the last set.
func TestRunGlassHints(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var logged bytes.Buffer

		people := &pagedPeople{onePerson: onePerson{}, lists: 0, down: atomic.Bool{}}
		s := &Service{
			store:       personKeys{PasskeyStore: nil},
			used:        nil,
			rp:          nil,
			audit:       nil,
			now:         time.Now,
			log:         slog.New(slog.NewTextHandler(&logged, nil)),
			authz:       nil,
			reach:       nil,
			freshWindow: nil,
			watch:       nil,
			principals:  people,
			lanes:       NewLanes(1),
			glass:       newGlassHints(),
			failures:    newGlassFailures(),
			decoy:       nil,
			first:       nil,
		}
		glass := []byte("prn-" + strconv.Itoa(2*principal.MaxLimit))

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})

		go func() {
			defer close(done)

			s.RunGlassHints(ctx)
		}()

		synctest.Wait()

		if people.lists != 2 || s.glass.queueOf(glass) == nil || len(s.glass.queues) != 1 {
			t.Fatalf("lists = %d, known = %d, want 2 pages and the one break-glass account",
				people.lists, len(s.glass.queues))
		}

		people.down.Store(true)

		<-time.NewTimer(GlassReload).C
		synctest.Wait()

		if people.lists != 3 || s.glass.queueOf(glass) == nil {
			t.Errorf("lists = %d, want one more after a minute and the last set", people.lists)
		}

		if text := logged.String(); !strings.Contains(text, "list down") || strings.Contains(text, string(glass)) {
			t.Errorf("log = %q, want the error and no credential ID", text)
		}

		cancel()
		<-done
	})
}

// queueService returns a service that knows the break-glass passkeys known.
func queueService(t *testing.T, known ...string) *Service {
	t.Helper()

	s := &Service{
		store:       nil,
		used:        nil,
		rp:          nil,
		audit:       nil,
		now:         time.Now,
		log:         nil,
		authz:       nil,
		reach:       nil,
		freshWindow: nil,
		watch:       nil,
		principals:  nil,
		lanes:       NewLanes(1),
		glass:       newGlassHints(),
		failures:    newGlassFailures(),
		decoy:       nil, first: nil,
	}
	for _, id := range known {
		s.glass.add([]byte(id))
	}

	return s
}

// hold makes the common queue hold n ends. The end i comes from address(i).
func hold(t *testing.T, s *Service, n int, address func(int) string) {
	t.Helper()

	for i := range n {
		if _, ok := s.lanes.waiting.Take(address(i)); !ok {
			t.Fatalf("end %d of %d was refused", i+1, n)
		}
	}
}

// TestWaitingEndsAreBounded fills the bound of one address, and then the bound of
// all addresses. One end more is refused at once and not after a wait. An end
// with a known break-glass passkey still gets its turn.
func TestWaitingEndsAreBounded(t *testing.T) {
	t.Parallel()

	const address, other = "192.0.2.1", "192.0.2.2"

	synctest.Test(t, func(t *testing.T) {
		s := queueService(t, "glass")
		begin := s.now()

		refused := func(when, source string) {
			if _, err := s.enterQueue(t.Context(), []byte("unknown"), source); !errors.Is(err, ErrBusy) {
				t.Errorf("%s: err = %v, want ErrBusy", when, err)
			}
		}

		hold(t, s, WaitingPerAddress, func(int) string { return address })

		refused("one address", address)

		turn, err := s.enterQueue(t.Context(), []byte("unknown"), other)
		if err != nil {
			t.Fatalf("another address: %v", err)
		}

		turn.done()

		hold(t, s, Waiting-WaitingPerAddress, strconv.Itoa)

		refused("all addresses", other)

		if _, err := s.enterQueue(t.Context(), []byte("glass"), address); err != nil {
			t.Errorf("known break-glass passkey: %v", err)
		}

		if waited := s.now().Sub(begin); waited != 0 {
			t.Errorf("waited %s, want no wait", waited)
		}
	})
}

// TestKnownPasskeyHasOnePlace sends many ends with one known credential ID. One
// has the place until it is done, also after its lookup, and the others wait. They
// take no turn of another break-glass passkey. The ends over the bound of the
// queue take the common queue. When each end is done, nothing is held.
func TestKnownPasskeyHasOnePlace(t *testing.T) {
	t.Parallel()

	const address = "192.0.2.1"

	s := queueService(t, "stolen", "other")

	first, err := s.enterQueue(ended(t), []byte("stolen"), address)
	if err != nil {
		t.Fatalf("first end: %v", err)
	}

	first.lookedUp()

	if _, err = s.enterQueue(ended(t), []byte("stolen"), "192.0.2.2"); !errors.Is(err, ErrBusy) {
		t.Errorf("second end = %v, want a wait that ends with ErrBusy", err)
	}

	second, err := s.enterQueue(ended(t), []byte("other"), address)
	if err != nil {
		t.Fatalf("another known passkey: %v", err)
	}

	// The one that holds the place counts too.
	own := s.glass.queueOf([]byte("stolen"))
	if own == nil {
		t.Fatal("the service forgot the passkey")
	}

	for range glassWaitingPerAddress - 1 {
		if _, ok := own.waiting.Take(address); !ok {
			t.Fatal("the queue was full too early")
		}
	}

	third, err := s.enterQueue(ended(t), []byte("stolen"), address)
	if err != nil {
		t.Fatalf("end over the bound of the queue: %v, want the common queue", err)
	}

	if n := s.lanes.lookups.Held(); n != 1 {
		t.Errorf("common lookups = %d, want 1", n)
	}

	third.lookedUp()

	if n := s.lanes.lookups.Held(); n != 0 {
		t.Errorf("common lookups after the lookup = %d, want 0", n)
	}

	third.done()
	second.done()
	first.done()

	if _, err = s.enterQueue(ended(t), []byte("stolen"), "192.0.2.3"); err != nil {
		t.Errorf("end after the first was done: %v", err)
	}
}

// TestEndOfAWaitGivesItsCountBack ends waits in both queues. They leave no count
// behind, or a flood of clients that leave would close the queues.
func TestEndOfAWaitGivesItsCountBack(t *testing.T) {
	t.Parallel()

	const address = "192.0.2.1"

	s := queueService(t, "glass")

	own := s.glass.queueOf([]byte("glass"))
	if own == nil {
		t.Fatal("the service does not know the passkey")
	}

	fill(t, s.lanes.lookups, address, LookupsPerAddress)
	fill(t, own.place, address, 1)

	for range 2 * WaitingPerAddress {
		for _, id := range []string{"glass", "unknown"} {
			if _, err := s.enterQueue(ended(t), []byte(id), address); !errors.Is(err, ErrBusy) {
				t.Fatalf("%s: err = %v, want ErrBusy", id, err)
			}
		}
	}

	if _, ok := s.lanes.waiting.Take(address); !ok {
		t.Error("the common queue is closed")
	}

	if _, ok := own.waiting.Take(address); !ok {
		t.Error("the queue of the passkey is closed")
	}
}

// TestDoneEndLeavesTheKnownQueue ends more sign-ins with one known passkey than its
// queue holds, one after the other, while the common queue is full. Each one gets
// its place, so an end that is done holds nothing.
func TestDoneEndLeavesTheKnownQueue(t *testing.T) {
	t.Parallel()

	const address = "192.0.2.1"

	s := queueService(t, "glass")
	hold(t, s, WaitingPerAddress, func(int) string { return address })

	for i := range glassWaiting + 1 {
		turn, err := s.enterQueue(ended(t), []byte("glass"), address)
		if err != nil {
			t.Fatalf("sign-in %d: %v", i+1, err)
		}

		turn.lookedUp()
		turn.done()
	}
}
