package runnerapi_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

const (
	clientAddrA = "198.51.100.1:4000"
	clientAddrB = "203.0.113.9:4000"
)

// clientSetter is a transport that gives each request of a test the source
// address that the test chose last.
type clientSetter struct {
	next http.RoundTripper
	addr atomic.Pointer[string]
}

func (c *clientSetter) RoundTrip(req *http.Request) (*http.Response, error) {
	if a := c.addr.Load(); a != nil {
		req = req.Clone(req.Context())
		req.Header.Set(testClientHeader, *a)
	}

	resp, err := c.next.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("round trip: %w", err)
	}

	return resp, nil
}

// refuseBodyDecode sends a body that does not decode to path and fails the test
// unless the answer is 400.
func refuseBodyDecode(t *testing.T, s *sessionEnv, path string) {
	t.Helper()

	status, body := s.sendHandoffBody(path, strings.NewReader("{not json"), validHandoffHeaders(""))
	if status != http.StatusBadRequest {
		t.Fatalf("body that does not decode = %d %s, want 400", status, body)
	}
}

// actAs makes the requests of the test server come from addr, and returns the
// function that changes the address.
func actAs(t *testing.T, s *sessionEnv, addr string) func(string) {
	t.Helper()

	c := s.server.Client()
	setter := &clientSetter{next: c.Transport, addr: atomic.Pointer[string]{}}
	c.Transport = setter

	set := func(a string) { setter.addr.Store(&a) }
	set(addr)

	return set
}

// requireClientEntries fails the test unless log holds exactly three denials of
// the session exchange, oldest first: a body that does not decode from the
// first client, then the same reason from the second client, then a proof that
// does not verify from the second client. Each has the source address of its
// client.
func requireClientEntries(t *testing.T, log *testAudit) {
	t.Helper()

	entries := log.entriesOf(sessionRefusedAction)
	if len(entries) != 3 {
		t.Fatalf("%s entries = %+v, want 3: the flood of one client hid the refusal of another",
			sessionRefusedAction, entries)
	}

	for i, want := range []struct{ reason, ip string }{
		{"body-decode", "198.51.100.1"}, {"body-decode", "203.0.113.9"}, {"proof-key", "203.0.113.9"},
	} {
		prefix := "session check refused: reason " + want.reason + " on POST "
		if entries[i].SourceIP != want.ip || !strings.HasPrefix(entries[i].Reason, prefix) {
			t.Fatalf("entry %d = %+v, want the reason %q and the source %s", i, entries[i], want.reason, want.ip)
		}
	}
}

// TestHandoffRefusalOfOneClientDoesNotHideAnother uses a limiter with a window
// of the default size. Client A sends 3 requests with a body that does not
// decode. Client B then sends the same refusal, and a proof that does not
// verify. The subject is the same for both clients, so the key of the limiter
// holds the client address: B gets its own entry for each reason, with its own
// source address. It fails when the key does not hold the address of the
// client, and when it does not hold the reason.
func TestHandoffRefusalOfOneClientDoesNotHideAnother(t *testing.T) {
	t.Parallel()

	for _, b := range wiringBackends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			s, log := newAuditedSessionEnv(t, b, nil)
			set := actAs(t, s, clientAddrA)

			for range 3 {
				refuseBodyDecode(t, s, protocol.PathSession)
			}

			set(clientAddrB)

			refuseBodyDecode(t, s, protocol.PathSession)

			x := s.newExchange(s.runner.handoff(s.work.Operation))
			_, x.signer = newKeyPair(t)

			if status, body := s.sendExchange(x); status != http.StatusUnauthorized {
				t.Fatalf("proof of another key = %d %s, want 401", status, body)
			}

			requireClientEntries(t, log)
		})
	}
}

// TestProxyHandoffRefusalOfOneClientDoesNotHideAnother is the same check for
// the proxy session route.
func TestProxyHandoffRefusalOfOneClientDoesNotHideAnother(t *testing.T) {
	t.Parallel()

	p := newProxyEnv(t)
	set := actAs(t, p.sessionEnv, clientAddrA)

	for range 3 {
		refuseBodyDecode(t, p.sessionEnv, protocol.PathProxySession)
	}

	set(clientAddrB)

	refuseBodyDecode(t, p.sessionEnv, protocol.PathProxySession)

	x := p.newExchange(runner.HandoffTokenPrefix + strings.Repeat("a", 64))
	_, x.signer = newKeyPair(t)

	if status, body := p.proxyExchange(x); status != http.StatusUnauthorized {
		t.Fatalf("proof of another key = %d %s, want 401", status, body)
	}

	requireClientEntries(t, p.audit)
}
