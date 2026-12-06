package refusal_test

import (
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// Bounds that the tests of a flood use. A flood of distinct clients must fit
// the room of the clients in the default table: half of one quarter of the
// table holds the keys of single clients, and half the aggregate keys.
const (
	singleRoom  = denylimit.DefaultMaxClientKeys - denylimit.DefaultMaxClientKeys/2
	networkRoom = denylimit.DefaultMaxClientKeys / 2
)

// floodHint is the hint of a refusal of a caller that no credential verified.
func floodHint() refusal.KeyHint { return refusal.KeyHint{Code: "proof-key", ByClient: true} }

// distinctNetworkV4 returns the address of client i, with one /24 for each client.
func distinctNetworkV4(i int) string {
	return fmt.Sprintf("10.%d.%d.7:4000", i/250, i%250)
}

// distinctNetworkV6 returns the address of client i with one /48 for each i.
func distinctNetworkV6(i int) string {
	return fmt.Sprintf("[2001:db8:%x::7]:4000", i+1)
}

// sameNetworkV6 returns the address of client i in the one /48 2001:db8:ffff::/48,
// with one /64 for each i.
func sameNetworkV6(i int) string {
	return fmt.Sprintf("[2001:db8:ffff:%x::7]:4000", i+1)
}

// fillSingles records one refusal from each of singleRoom clients with
// distinct networks, so that the room of the single clients is full.
func fillSingles(t *testing.T, rec *refusal.Recorder, who identity.Principal) {
	t.Helper()

	for i := range singleRoom {
		rec.RecordKeyed(t.Context(), fromClient(t, distinctNetworkV4(i)), who, keyedDenial("fill"), floodHint())
	}
}

// entriesWithAction counts the entries of store with action.
func entriesWithAction(entries []audit.Entry, action string) int {
	n := 0

	for i := range entries {
		if entries[i].Action == action {
			n++
		}
	}

	return n
}

// TestClientFloodDoesNotTakeTheKeysOfAuthenticatedPrincipals sends refusals of
// 5000 clients, each from its own IPv4 network, and then a refusal of an
// authenticated principal. The flood stops at the room of the clients, so the
// principal gets an entry of its own, and the table keeps room for it. Without the
// bound of the clients, the flood would fill the table of 4096 keys and the
// principal would only be a count in the overflow entry.
func TestClientFloodDoesNotTakeTheKeysOfAuthenticatedPrincipals(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	limiter := longLimiter()
	rec := newRecorder(t, store, limiter, &failures)
	anonymous := person("unverified-launcher")

	for i := range 5000 {
		rec.RecordKeyed(t.Context(), fromClient(t, distinctNetworkV4(i)), anonymous, keyedDenial("flood"), floodHint())
	}

	if got, limit := limiter.Len(), denylimit.DefaultMaxClientKeys; got > limit {
		t.Fatalf("the table holds %d keys after the flood, want at most %d", got, limit)
	}

	before := len(store.entries)

	// A different principal refuses on each of the first 100 keys: each gets its
	// own entry, because the table still has room.
	for i := range 100 {
		who := person(fmt.Sprintf("bo%d@example.com", i))
		rec.Record(t.Context(), fromClient(t, "198.51.100.7:4000"), who, keyedDenial("denied"))
	}

	if got := len(store.entries) - before; got != 100 {
		t.Fatalf("100 authenticated refusals wrote %d entries, want 100: the flood used their room", got)
	}

	for _, e := range store.entries[before:] {
		if e.Action == "denials:suppressed" {
			t.Fatalf("an authenticated refusal went into the overflow entry: %+v", e)
		}
	}
}

// TestClientFloodBeyondEveryRoomGoesIntoTheOverflowEntry sends refusals of
// clients from more networks than the table can hold for clients. The refusals
// beyond the two rooms go into the overflow entry, and the table stays inside
// its bound.
func TestClientFloodBeyondEveryRoomGoesIntoTheOverflowEntry(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	limiter := longLimiter()
	rec := newRecorder(t, store, limiter, &failures)
	anonymous := person("unverified-launcher")

	for i := range singleRoom + networkRoom + 50 {
		rec.RecordKeyed(t.Context(), fromClient(t, distinctNetworkV4(i)), anonymous, keyedDenial("flood"), floodHint())
	}

	if got := limiter.Len(); got != singleRoom+networkRoom {
		t.Fatalf("the table holds %d keys, want %d: single clients and networks", got, singleRoom+networkRoom)
	}

	if got := entriesWithAction(store.entries, "denials:suppressed"); got != 1 {
		t.Fatalf("%d overflow entries, want 1 for the clients beyond both rooms", got)
	}
}

// TestClientFloodOfOneNetworkIsOneAggregateEntry fills the room of the single
// clients. Then 2000 refusals come from one IPv4 /24. They write one entry, for
// the aggregate of the network, and the flush entry carries their count and the
// first client of the network.
func TestClientFloodOfOneNetworkIsOneAggregateEntry(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	limiter := longLimiter()
	rec := newRecorder(t, store, limiter, &failures)
	anonymous := person("unverified-launcher")

	fillSingles(t, rec, anonymous)

	before := len(store.entries)

	for i := range 2000 {
		req := fromClient(t, fmt.Sprintf("203.0.113.%d:4000", i%250+1))
		rec.RecordKeyed(t.Context(), req, anonymous, keyedDenial("flood"), floodHint())
	}

	if got := len(store.entries) - before; got != 1 {
		t.Fatalf("2000 refusals of one /24 wrote %d entries, want 1", got)
	}

	first := store.entries[before]
	if first.SourceIP != "203.0.113.1" || !strings.Contains(first.Reason, "203.0.113.0/24") {
		t.Fatalf("entry = source %q reason %q, want the first client and its network", first.SourceIP, first.Reason)
	}

	rec.Flush(t.Context())

	counts := store.entries[before+1:]
	if len(counts) != 1 {
		t.Fatalf("the flush wrote %d entries, want 1 for the aggregate: %+v", len(counts), counts)
	}

	for _, want := range []string{"1999 further refusals", "203.0.113.0/24", "first client 203.0.113.1"} {
		if !strings.Contains(counts[0].Reason, want) {
			t.Fatalf("flush entry = %q, want it to hold %q", counts[0].Reason, want)
		}
	}
}

// TestClientFloodOfOneIPv6NetworkIsOneAggregateEntry is the same as the test of
// the IPv4 network, with 2000 clients from 2000 /64 prefixes of one /48.
func TestClientFloodOfOneIPv6NetworkIsOneAggregateEntry(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	limiter := longLimiter()
	rec := newRecorder(t, store, limiter, &failures)
	anonymous := person("unverified-launcher")

	fillSingles(t, rec, anonymous)

	before := len(store.entries)

	for i := range 2000 {
		rec.RecordKeyed(t.Context(), fromClient(t, sameNetworkV6(i)), anonymous, keyedDenial("flood"), floodHint())
	}

	if got := len(store.entries) - before; got != 1 {
		t.Fatalf("2000 refusals of one /48 wrote %d entries, want 1", got)
	}

	if !strings.Contains(store.entries[before].Reason, "2001:db8:ffff::/48") {
		t.Fatalf("entry reason = %q, want the network 2001:db8:ffff::/48", store.entries[before].Reason)
	}

	rec.Flush(t.Context())

	counts := store.entries[before+1:]
	if len(counts) != 1 || !strings.Contains(counts[0].Reason, "1999 further refusals") ||
		!strings.Contains(counts[0].Reason, "first client 2001:db8:ffff:1::/64") {
		t.Fatalf("flush entries = %+v, want one count of 1999 with the first client", counts)
	}
}

// TestClientFloodOfTwoNetworksKeepsTwoAggregates checks that the aggregate key is
// per network and per code: two networks write two entries, and a second code
// from one of them writes a third.
func TestClientFloodOfTwoNetworksKeepsTwoAggregates(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, longLimiter(), &failures)
	anonymous := person("unverified-launcher")

	fillSingles(t, rec, anonymous)

	before := len(store.entries)

	for i := range 10 {
		rec.RecordKeyed(t.Context(), fromClient(t, fmt.Sprintf("203.0.113.%d:4000", i+1)), anonymous,
			keyedDenial("flood"), floodHint())
		rec.RecordKeyed(t.Context(), fromClient(t, fmt.Sprintf("198.51.100.%d:4000", i+1)), anonymous,
			keyedDenial("flood"), floodHint())
	}

	other := refusal.KeyHint{Code: "body-decode", ByClient: true}
	rec.RecordKeyed(t.Context(), fromClient(t, "203.0.113.200:4000"), anonymous, keyedDenial("other"), other)

	if got := len(store.entries) - before; got != 3 {
		t.Fatalf("wrote %d entries, want 3: two networks and a second code", got)
	}
}

// TestClientFloodOfIPv6NetworksAggregatesByFortyEightBits checks that two
// addresses that share a /48 but not a /64 share the aggregate, and two that
// differ in the /48 do not.
func TestClientFloodOfIPv6NetworksAggregatesByFortyEightBits(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, longLimiter(), &failures)
	anonymous := person("unverified-launcher")

	fillSingles(t, rec, anonymous)

	before := len(store.entries)

	rec.RecordKeyed(t.Context(), fromClient(t, "[2001:db8:1:1::7]:4000"), anonymous, keyedDenial("a"), floodHint())
	rec.RecordKeyed(t.Context(), fromClient(t, "[2001:db8:1:2::7]:4000"), anonymous, keyedDenial("a"), floodHint())
	rec.RecordKeyed(t.Context(), fromClient(t, distinctNetworkV6(2)), anonymous, keyedDenial("a"), floodHint())

	if got := len(store.entries) - before; got != 2 {
		t.Fatalf("wrote %d entries, want 2: one /48 shared by two clients, and one other /48", got)
	}
}

// TestClientFloodDoesNotHideAKnownClient checks that a client that already has
// its own key keeps it after the room of the single clients is full: it is not
// moved into an aggregate, and its later refusals count in its own key.
func TestClientFloodDoesNotHideAKnownClient(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, longLimiter(), &failures)
	anonymous := person("unverified-launcher")

	rec.RecordKeyed(t.Context(), fromClient(t, "198.51.100.7:4000"), anonymous, keyedDenial("a"), floodHint())
	fillSingles(t, rec, anonymous)

	before := len(store.entries)

	rec.RecordKeyed(t.Context(), fromClient(t, "198.51.100.7:4001"), anonymous, keyedDenial("a"), floodHint())
	rec.RecordKeyed(t.Context(), fromClient(t, "198.51.100.8:4001"), anonymous, keyedDenial("a"), floodHint())

	if got := len(store.entries) - before; got != 1 {
		t.Fatalf("wrote %d entries, want 1: the known client counts, the new client opens the aggregate", got)
	}
}

// TestSubjectWithTheTextOfAClientDoesNotHideTheClient sends a refusal of an
// authenticated principal whose subject is the address of an anonymous client,
// and a refusal of that client, with the same action, kind and scope. Each
// writes an entry of its own: a subject is any claim text of an identity
// provider, so it must not share the window of a client.
func TestSubjectWithTheTextOfAClientDoesNotHideTheClient(t *testing.T) {
	t.Parallel()

	for _, order := range []string{"client first", "principal first"} {
		store, failures := newFakeStore(nil), 0
		rec := newRecorder(t, store, longLimiter(), &failures)
		lookalike := person("198.51.100.7")
		anonymous := person("unverified-launcher")

		client := func() {
			rec.RecordKeyed(
				t.Context(),
				fromClient(t, "198.51.100.7:4000"),
				anonymous,
				keyedDenial("same"),
				floodHint(),
			)
		}
		principal := func() {
			rec.RecordKeyed(t.Context(), fromClient(t, "198.51.100.7:4000"), lookalike, keyedDenial("same"),
				refusal.KeyHint{Code: "proof-key", ByClient: false})
		}

		if order == "client first" {
			client()
			principal()
		} else {
			principal()
			client()
		}

		if got := len(store.entries); got != 2 {
			t.Fatalf("%s: %d entries, want 2: the principal and the client share one window", order, got)
		}

		// The second refusal must not go into the overflow entry: it needs a
		// key of its own, not only a refusal to share the slot of the other.
		if got := entriesWithAction(store.entries, "denials:suppressed"); got != 0 {
			t.Fatalf("%s: %d overflow entries, want 0: the principal and the client share a slot", order, got)
		}
	}
}
