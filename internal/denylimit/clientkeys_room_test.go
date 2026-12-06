package denylimit_test

import (
	"fmt"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/denylimit"
)

// TestPrincipalKeyWithTheTextOfAClientIsNotTheKeyOfTheClient checks that a key
// of Allow, whose principal has the same text as a client and the same action,
// kind and scope, has its own window. The text of a subject is any claim text of
// an identity provider.
func TestPrincipalKeyWithTheTextOfAClientIsNotTheKeyOfTheClient(t *testing.T) {
	t.Parallel()

	same := denylimit.Key{Principal: "198.51.100.7", Action: "unit:write", Kind: "server", Scope: "@server"}

	for _, order := range []string{"client first", "principal first"} {
		l := clientLimiter(newClock())

		var first, second denylimit.Decision

		if order == "client first" {
			first = l.AllowClient(same, "198.51.100.0/24", 0)
			second = l.Allow(same)
		} else {
			first = l.Allow(same)
			second = l.AllowClient(same, "198.51.100.0/24", 0)
		}

		if !first.Write || !second.Write {
			t.Fatalf(
				"%s: client and principal with one text: write %v and %v, want both to write",
				order,
				first.Write,
				second.Write,
			)
		}

		if got := l.Len(); got != 2 {
			t.Fatalf("%s: Len = %d, want 2 keys", order, got)
		}
	}
}

// TestPrincipalKeyWithANetworkKindIsNotTheKeyOfANetwork checks that a key of
// Allow with the principal, the action, the scope and the "network:" kind of the
// aggregate key of a network has its own window, so that it neither hides nor
// counts in that aggregate key.
func TestPrincipalKeyWithANetworkKindIsNotTheKeyOfANetwork(t *testing.T) {
	t.Parallel()

	l := clientLimiter(newClock())

	// Clients 0 and 4 fill the single room. Client 41 joins the network net-10.
	allowClient(l, 0)
	allowClient(l, 4)

	if d := allowClient(l, 41); !d.Write || d.Network != "net-10" {
		t.Fatalf("client 41: %+v, want the first entry of the key of net-10", d)
	}

	d := l.Allow(denylimit.Key{Principal: "net-10", Action: "unit:write", Kind: "network:server", Scope: "@server"})
	if !d.Write || d.Overflow || d.Network != "" {
		t.Fatalf("principal with the kind of a network key: %+v, want an entry of its own", d)
	}

	// The network key keeps its own count.
	if d := allowClient(l, 42); d.Write {
		t.Fatalf("second client of net-10: %+v, want it counted in the window of the network", d)
	}
}

// TestNetworkRoomIsFreeAfterTheWindow checks that the sweep gives back the room
// of two or more network keys, so that a later network gets a key of its own.
func TestNetworkRoomIsFreeAfterTheWindow(t *testing.T) {
	t.Parallel()

	c := newClock()
	l := clientLimiter(c)

	// Two single clients and two network keys fill the room of 4.
	for i := range 4 {
		allowClient(l, i*4)
	}

	c.advance(2 * time.Minute)
	l.Allow(key("person"))

	for i := range 2 {
		allowClient(l, 100+i*4)
	}

	for i := range 2 {
		d := allowClient(l, 200+i*4)
		if !d.Write || d.Overflow || d.Network == "" {
			t.Fatalf("network %d after the window: %+v, want a key of a network of its own", i, d)
		}
	}
}

// TestClientKeysBeyondAFullTableGoIntoOverflow checks that a client never takes
// a slot beyond MaxKeys when other keys fill the table. It tests the room of
// single clients and the room of networks.
func TestClientKeysBeyondAFullTableGoIntoOverflow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		singles  int
		clientAt int
	}{
		{name: "single room", singles: 0, clientAt: 0},
		{name: "network room", singles: 2, clientAt: 400},
	} {
		l := clientLimiter(newClock())

		for i := range tc.singles {
			allowClient(l, i*4)
		}

		for i := 0; l.Len() < 16; i++ {
			l.Allow(key(fmt.Sprintf("person-%d", i)))
		}

		d := allowClient(l, tc.clientAt)
		if !d.Overflow {
			t.Fatalf("%s: client on a full table: %+v, want the overflow", tc.name, d)
		}

		if got := l.Len(); got != 16 {
			t.Fatalf("%s: Len = %d, want 16 (MaxKeys)", tc.name, got)
		}
	}
}
