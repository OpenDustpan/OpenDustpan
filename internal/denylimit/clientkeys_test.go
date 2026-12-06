package denylimit_test

import (
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
)

// clientKey returns the key of client i.
func clientKey(i int) denylimit.Key {
	return denylimit.Key{
		Principal: fmt.Sprintf("client-%d", i), Action: "unit:write", Kind: "server", Scope: "@server",
	}
}

// allowClient records a denial of client i, with one network for each 4 clients.
func allowClient(l *denylimit.Limiter, i int) denylimit.Decision {
	return l.AllowClient(clientKey(i), fmt.Sprintf("net-%d", i/4), 0)
}

// clientLimiter returns a limiter with a table of 16 keys. The room of the
// clients is 4 keys: 2 for single clients and 2 for networks.
func clientLimiter(c *clock) *denylimit.Limiter {
	return denylimit.New(denylimit.Config{
		Window: time.Minute, MaxKeys: 16, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: c.now,
	})
}

// TestClientKeysStopAtTheirRoom sends clients from many networks and checks that
// the table never holds more than the room of the clients, and that the keys
// of other principals still find room.
func TestClientKeysStopAtTheirRoom(t *testing.T) {
	t.Parallel()

	l := clientLimiter(newClock())

	for i := range 100 {
		allowClient(l, i*4)
	}

	if got := l.Len(); got != 4 {
		t.Fatalf("Len = %d after the flood, want 4", got)
	}

	for i := range 12 {
		if d := l.Allow(key(fmt.Sprintf("person-%d", i))); !d.Write || d.Overflow {
			t.Fatalf("person %d: decision %+v, want its own entry", i, d)
		}
	}
}

// TestClientKeyBeyondTheSingleRoomJoinsItsNetwork checks that a client beyond
// the room of single clients goes into the aggregate key of its network, that a
// second client of that network counts in it, and that the aggregate names the
// first client.
func TestClientKeyBeyondTheSingleRoomJoinsItsNetwork(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := clientLimiter(c)

	allowClient(l, 0)
	allowClient(l, 4)

	first := allowClient(l, 41)
	if !first.Write || first.Overflow || first.Network != "net-10" || first.First != "client-41" {
		t.Fatalf("first client of a network: %+v, want a write for net-10 with the first client", first)
	}

	if d := allowClient(l, 42); d.Write || d.Overflow {
		t.Fatalf("second client of the network: %+v, want a count", d)
	}

	c.advance(2 * time.Minute)

	pending := l.Allow(key("person")).Flush
	if len(pending) != 1 || pending[0].Suppressed != 1 || pending[0].First != "client-41" ||
		pending[0].Network != "net-10" {
		t.Fatalf("flush = %+v, want the one count of the network with its first client", pending)
	}
}

// TestNetworkRoomFullGoesIntoOverflow checks the last step: when both rooms are
// full, a new network goes into the overflow aggregate.
func TestNetworkRoomFullGoesIntoOverflow(t *testing.T) {
	t.Parallel()

	l := clientLimiter(newClock())

	for i := range 4 {
		allowClient(l, i*4)
	}

	if d := allowClient(l, 400); !d.Write || !d.Overflow {
		t.Fatalf("decision = %+v, want the first write of the overflow entry", d)
	}

	if got := l.Len(); got != 4 {
		t.Fatalf("Len = %d, want 4", got)
	}
}

// TestClientRoomIsFreeAfterTheWindow checks that the sweep gives back the room
// of a client key and of a network key. Without it, the room would stay full for
// the life of the process.
func TestClientRoomIsFreeAfterTheWindow(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := clientLimiter(c)

	for i := range 4 {
		allowClient(l, i*4)
	}

	c.advance(2 * time.Minute)
	l.Allow(key("person"))

	if got := l.Len(); got != 1 {
		t.Fatalf("Len = %d after the window, want 1: the keys of clients were not forgotten", got)
	}

	for i := range 2 {
		if d := allowClient(l, 100+i*4); !d.Write || d.Overflow || d.Network != "" {
			t.Fatalf("client %d after the window: %+v, want its own entry", i, d)
		}
	}
}

// TestNetworkKeyIsNotAPrincipalKey checks that the aggregate key of a network
// never equals the key of a principal whose subject is the network text.
func TestNetworkKeyIsNotAPrincipalKey(t *testing.T) {
	t.Parallel()

	l := clientLimiter(newClock())

	allowClient(l, 0)
	allowClient(l, 4)
	allowClient(l, 41)

	d := l.Allow(denylimit.Key{Principal: "net-10", Action: "unit:write", Kind: "server", Scope: "@server"})
	if !d.Write || d.Overflow {
		t.Fatalf("principal named like a network: %+v, want its own entry", d)
	}
}

// TestReleaseOfANetworkWriteKeepsTheCount checks that Release for a client that
// joined the aggregate of its network makes the next refusal of that network
// write the entry, with the count of the failed one.
func TestReleaseOfANetworkWriteKeepsTheCount(t *testing.T) {
	t.Parallel()

	l := clientLimiter(newClock())

	allowClient(l, 0)
	allowClient(l, 4)

	d := allowClient(l, 41)
	l.Release(clientKey(41), d)

	next := allowClient(l, 42)
	if !next.Write || next.Suppressed != 1 {
		t.Fatalf("next = %+v, want a write that carries the count 1 of the failed entry", next)
	}
}

// TestDrainReturnsTheNetworkCount checks that Drain gives the count and the
// first client of an aggregate key, and that the room is empty after it.
func TestDrainReturnsTheNetworkCount(t *testing.T) {
	t.Parallel()

	l := clientLimiter(newClock())

	allowClient(l, 0)
	allowClient(l, 4)
	allowClient(l, 41)
	allowClient(l, 42)
	allowClient(l, 43)

	got := l.Drain()
	if len(got) != 1 || got[0].Suppressed != 2 || got[0].First != "client-41" || got[0].Network != "net-10" {
		t.Fatalf("Drain = %+v, want the count 2 of net-10 with the first client client-41", got)
	}

	for i := range 2 {
		if d := allowClient(l, 200+i*4); !d.Write || d.Overflow || d.Network != "" {
			t.Fatalf("client %d after Drain: %+v, want its own entry", i, d)
		}
	}
}
