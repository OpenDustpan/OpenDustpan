package refusal_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/identity"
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
