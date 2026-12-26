package refusal_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// keyedDenial returns the denial of the tests of the key: the same action and
// object for every reason, as the refusals of one route have.
func keyedDenial(reason string) refusal.Denial {
	return refusal.Denial{
		Action: identity.ActionUnitWrite, Object: identity.ServerObject(),
		Reason: "refused: reason " + reason, ReasonWithin: nil, Window: 0,
	}
}

// longLimiter is a limiter whose window does not end during a test.
func longLimiter() *denylimit.Limiter {
	return denylimit.New(denylimit.Config{
		Window: time.Hour, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: nil,
	})
}

func fromClient(t *testing.T, addr string) *http.Request {
	t.Helper()

	req := request(t, "/runner/v1/session")
	req.RemoteAddr = addr

	return req
}

// TestKeyedFloodOfOneReasonDoesNotHideAnotherReason sends a flood of refusals
// with one reason code from one client, and then a refusal with another code
// from the same client in the same window. All have the same subject, action and
// object kind. The other reason must get an entry of its own, with its reason
// and the source address. Without the code in the key, the second reason would
// only be a count in "further refusals", with no reason and no address.
func TestKeyedFloodOfOneReasonDoesNotHideAnotherReason(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, longLimiter(), &failures)
	who := person("unverified-launcher")
	hint := func(code string) refusal.KeyHint { return refusal.KeyHint{Code: code, ByClient: true} }

	for range 50 {
		req := fromClient(t, "198.51.100.7:4000")
		rec.RecordKeyed(t.Context(), req, who, keyedDenial("body-decode"), hint("body-decode"))
	}

	rec.RecordKeyed(t.Context(), fromClient(t, "198.51.100.7:4001"), who, keyedDenial("proof-key"), hint("proof-key"))

	if len(store.entries) != 2 {
		t.Fatalf("wrote %d entries, want 2: the first of the flood and the other reason", len(store.entries))
	}

	e := store.entries[1]
	if !strings.Contains(e.Reason, "reason proof-key") || e.SourceIP != "198.51.100.7" {
		t.Fatalf("entry = reason %q source %q, want the reason proof-key from 198.51.100.7", e.Reason, e.SourceIP)
	}

	if strings.Contains(e.Reason, "further refusals") {
		t.Fatalf("entry = %q: the other reason is only a count", e.Reason)
	}
}

// TestKeyedFloodOfOneClientDoesNotHideAnotherClient sends a flood of one reason
// from one client, and then the same reason from another client. The second
// client gets an entry with its own address.
func TestKeyedFloodOfOneClientDoesNotHideAnotherClient(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, longLimiter(), &failures)
	who := person("unverified-launcher")
	hint := refusal.KeyHint{Code: "proof-key", ByClient: true}

	for range 50 {
		rec.RecordKeyed(t.Context(), fromClient(t, "198.51.100.7:4000"), who, keyedDenial("proof-key"), hint)
	}

	rec.RecordKeyed(t.Context(), fromClient(t, "203.0.113.9:4000"), who, keyedDenial("proof-key"), hint)

	if len(store.entries) != 2 || store.entries[1].SourceIP != "203.0.113.9" {
		t.Fatalf("entries = %+v, want one entry for each client", store.entries)
	}
}

// TestRecordWithoutHintKeepsTheKey checks that Record keeps its key for the
// callers that give no hint: the same subject, action and object kind share one
// entry in one window, whatever the reason or the client is.
func TestRecordWithoutHintKeepsTheKey(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, longLimiter(), &failures)
	who := person("bo@example.com")

	rec.Record(t.Context(), fromClient(t, "198.51.100.7:4000"), who, keyedDenial("one"))
	rec.Record(t.Context(), fromClient(t, "203.0.113.9:4000"), who, keyedDenial("two"))

	if len(store.entries) != 1 {
		t.Fatalf("wrote %d entries, want 1: Record keys by subject, action and kind", len(store.entries))
	}
}

// TestFailedAppendGivesTheWriteBack checks that a refusal whose append failed
// does not use the entry of its window: the next refusal of the same key writes
// its entry. Without the release, the window would hold the count of a refusal
// that no entry carries.
func TestFailedAppendGivesTheWriteBack(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(errDiskFull), 0
	rec := newRecorder(t, store, longLimiter(), &failures)
	who := person("unverified-launcher")
	hint := refusal.KeyHint{Code: "nonce-replay", ByClient: true}

	rec.RecordKeyed(t.Context(), fromClient(t, "198.51.100.7:4000"), who, keyedDenial("nonce-replay"), hint)

	if failures != 1 || len(store.entries) != 0 {
		t.Fatalf("after the failed append: %d failures, %d entries, want 1 and 0", failures, len(store.entries))
	}

	store.failWith = nil

	rec.RecordKeyed(t.Context(), fromClient(t, "198.51.100.7:4001"), who, keyedDenial("nonce-replay"), hint)

	if len(store.entries) != 1 {
		t.Fatalf("wrote %d entries after the store recovered, want 1: the failed write was not given back",
			len(store.entries))
	}
}

// TestKeyedIPv6ClientsOfOneNetworkShareAKey sends refusals from five addresses
// of one /64 network, and then from a second network. The five share the key of
// the network, so only the first writes an entry, and the second network gets
// its own. Without the prefix, each address would open a key: a flood from one
// network of 2^64 addresses would fill the table of the limiter.
func TestKeyedIPv6ClientsOfOneNetworkShareAKey(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, longLimiter(), &failures)
	who := person("unverified-launcher")
	hint := refusal.KeyHint{Code: "proof-key", ByClient: true}

	for _, addr := range []string{
		"[2001:db8:1::1]:4000", "[2001:db8:1::2]:4000", "[2001:db8:1:0:abcd::1]:4000",
		"[2001:db8:1:0:ffff:ffff:ffff:ffff]:4000", "[2001:db8:1::]:4000",
	} {
		rec.RecordKeyed(t.Context(), fromClient(t, addr), who, keyedDenial("proof-key"), hint)
	}

	if len(store.entries) != 1 {
		t.Fatalf("wrote %d entries for 5 addresses of one /64, want 1", len(store.entries))
	}

	rec.RecordKeyed(t.Context(), fromClient(t, "[2001:db8:2::1]:4000"), who, keyedDenial("proof-key"), hint)

	if len(store.entries) != 2 || store.entries[1].SourceIP != "2001:db8:2::1" {
		t.Fatalf("entries = %+v, want one more entry for the second network", store.entries)
	}
}

// TestKeyedIPv4MappedClientIsItsIPv4Address checks that an IPv4 address and its
// IPv4-mapped IPv6 form share one key, so a client cannot use both forms to get
// two entries.
func TestKeyedIPv4MappedClientIsItsIPv4Address(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, longLimiter(), &failures)
	who := person("unverified-launcher")
	hint := refusal.KeyHint{Code: "proof-key", ByClient: true}

	rec.RecordKeyed(t.Context(), fromClient(t, "198.51.100.7:4000"), who, keyedDenial("proof-key"), hint)
	rec.RecordKeyed(t.Context(), fromClient(t, "[::ffff:198.51.100.7]:4000"), who, keyedDenial("proof-key"), hint)

	if len(store.entries) != 1 {
		t.Fatalf("wrote %d entries for one IPv4 address in two forms, want 1", len(store.entries))
	}
}

// TestKeyCodeIsCutAtTheBound documents the cut of a code: Record keeps the
// first MaxCodeBytes bytes, so two codes that share them share a key and the
// second of one window is only a count. A caller keeps each code inside the
// bound, so that its codes stay apart.
func TestKeyCodeIsCutAtTheBound(t *testing.T) {
	t.Parallel()

	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, longLimiter(), &failures)
	who := person("unverified-launcher")

	prefix := strings.Repeat("c", refusal.MaxCodeBytes)

	rec.RecordKeyed(t.Context(), fromClient(t, "198.51.100.7:4000"), who, keyedDenial("one"),
		refusal.KeyHint{Code: prefix + "1", ByClient: true})
	rec.RecordKeyed(t.Context(), fromClient(t, "198.51.100.7:4000"), who, keyedDenial("two"),
		refusal.KeyHint{Code: prefix + "2", ByClient: true})

	if len(store.entries) != 1 {
		t.Fatalf("wrote %d entries for two codes that share %d bytes, want 1: the cut joins them",
			len(store.entries), refusal.MaxCodeBytes)
	}

	other := refusal.KeyHint{Code: strings.Repeat("d", refusal.MaxCodeBytes-1) + "1", ByClient: true}
	rec.RecordKeyed(t.Context(), fromClient(t, "198.51.100.7:4000"), who, keyedDenial("three"), other)

	if len(store.entries) != 2 {
		t.Fatalf("wrote %d entries after a code that differs inside the bound, want 2", len(store.entries))
	}
}

// TestFailedOverflowAppendGivesTheWriteBack checks the same release for the
// entry of the overflow of the limiter. Its table holds one key. The first key
// writes its entry. A second key finds the table full, and its overflow entry
// fails to append. The overflow gives its write back, so a third key writes the
// overflow entry after the store works again. Without the release, the window
// would hold the count of an entry that was never written.
func TestFailedOverflowAppendGivesTheWriteBack(t *testing.T) {
	t.Parallel()

	lim := denylimit.New(denylimit.Config{
		Window: time.Hour, MaxKeys: 1, MaxFlush: 0, MaxKeysPerPrincipal: 1, Now: nil,
	})
	store, failures := newFakeStore(nil), 0
	rec := newRecorder(t, store, lim, &failures)

	record := func(subject string) {
		rec.Record(t.Context(), fromClient(t, "198.51.100.7:4000"), person(subject), keyedDenial("x"))
	}

	record("first")

	if len(store.entries) != 1 {
		t.Fatalf("wrote %d entries for the first key, want 1", len(store.entries))
	}

	store.failWith = errDiskFull

	record("second")

	if failures != 1 || len(store.entries) != 1 {
		t.Fatalf("after the failed overflow: %d failures, %d entries, want 1 and 1", failures, len(store.entries))
	}

	store.failWith = nil

	record("third")

	if len(store.entries) != 2 {
		t.Fatalf("wrote %d entries after the store recovered, want 2: the overflow write was not given back",
			len(store.entries))
	}
}

// TestReasonForNamesAnOutage checks the reason for each class of error of the
// Authorizer. A refusal stays a refusal, also when it wraps an outage.
func TestReasonForNamesAnOutage(t *testing.T) {
	t.Parallel()

	lost := fmt.Errorf("read the grants: %w", namespace.ErrUnavailable)

	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"a refusal", identity.ErrDenied, refusal.ReasonPolicy},
		{"a refusal that wraps an outage", fmt.Errorf("%w: %w", identity.ErrDenied, lost), refusal.ReasonPolicy},
		{"an outage", lost, refusal.ReasonStoreLost},
		{"another error", errStoreDown, refusal.ReasonFailed},
	} {
		if got := refusal.ReasonFor(tc.err); got != tc.want {
			t.Errorf("%s: reason = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestOutageAndRefusalEachWriteAnEntry checks that a refusal and an outage in
// the same window do not hide each other, in both orders. The subject, the
// action and the object are the same. A repeat of each one writes no entry.
func TestOutageAndRefusalEachWriteAnEntry(t *testing.T) {
	t.Parallel()

	refused, outage := keyedDenial("gate"), keyedDenial("")
	outage.Reason = refusal.ReasonStoreLost

	for _, order := range [][]refusal.Denial{{refused, outage}, {outage, refused}} {
		store, failures := newFakeStore(nil), 0
		rec := newRecorder(t, store, longLimiter(), &failures)

		for range 2 {
			for _, d := range order {
				rec.Record(t.Context(), fromClient(t, "198.51.100.7:4000"), person("bo@example.com"), d)
			}
		}

		if len(store.entries) != 2 || !strings.HasPrefix(store.entries[0].Reason, order[0].Reason) ||
			!strings.HasPrefix(store.entries[1].Reason, order[1].Reason) {
			t.Fatalf("entries = %+v, want one for %q and one for %q", store.entries, order[0].Reason, order[1].Reason)
		}
	}
}
