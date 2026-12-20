package gitfetch_test

import (
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/gitfetch"
	"opendustpan.org/opendustpan/internal/source"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

// Each test of this file checks a weakness that a review of the package
// found, so that the weakness does not come back.

// resets is a Git host that sends the start of the pack and then resets the
// connection, as a network does that drops a connection in the middle of a
// transfer.
type resets struct{}

func (resets) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	drain(r)

	if r.Method != http.MethodPost {
		goodScript().advert.write(w)

		return
	}

	w.Header().Set("Content-Type", typeResult)
	send(w, pkt("packfile\n"))

	hj, ok := w.(http.Hijacker)
	if !ok {
		return
	}

	conn, _, err := hj.Hijack()
	if err != nil {
		return
	}

	// A close of the TCP connection with no linger time sends a reset, and
	// not the orderly end of a TLS connection.
	tlsConn, ok := conn.(interface{ NetConn() net.Conn })
	if !ok {
		return
	}

	raw, ok := tlsConn.NetConn().(*net.TCPConn)
	if !ok || raw.SetLinger(0) != nil {
		return
	}

	if closeErr := raw.Close(); closeErr != nil {
		return
	}
}

// TestConnectionThatEndsInThePackGivesNoAddress checks a connection that
// the network ends while the pack arrives. The error is the one text of a
// failed connection, or the end of the answer: it holds no address of the
// server or of the Git host, and the fetch can be tried again.
func TestConnectionThatEndsInThePackGivesNoAddress(t *testing.T) {
	t.Parallel()

	host := serve(t, "example.com", resets{}).givesToken()
	h := newHarness(t, local(host), host)

	res := h.fetch(t.Context(), request(testRepository, scriptedCommit()))
	h.wantClass(t, res, classRetry)

	if !errors.Is(res.err, gitfetch.ErrConnection) {
		t.Fatalf("Fetch = %v, want the one error of a failed connection", res.err)
	}

	for _, text := range []string{loopback, "127.0.0.1", "read tcp", "->"} {
		if strings.Contains(res.err.Error(), text) {
			t.Fatalf("Fetch = %q, which holds %q: the reason of a job must hold no address", res.err, text)
		}
	}
}

var errBlobStore = errors.New("the blob store is not there")

// failingWriter is a writer of the pack that fails as a client of a network
// service does.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, &net.OpError{Op: "write", Net: "tcp", Source: nil, Addr: nil, Err: errBlobStore}
}

// TestErrorOfTheWriterIsNotAConnectionError checks that an error of the
// writer of the pack, also an error of a network, reaches the caller as it
// is: it is not the failed connection to the Git host, and the log does not
// say so.
func TestErrorOfTheWriterIsNotAConnectionError(t *testing.T) {
	t.Parallel()

	host := serve(t, "example.com", goodScript()).givesToken()
	h := newHarness(t, local(host), host)

	_, _, err := h.adapter.For(callerEntry()).Fetch(t.Context(), request(testRepository, scriptedCommit()),
		failingWriter{})
	if !errors.Is(err, errBlobStore) || errors.Is(err, gitfetch.ErrConnection) ||
		errors.Is(err, source.ErrFetchFailed) {
		t.Fatalf("Fetch = %v, want the error of the writer, which the caller can try again", err)
	}

	if logs := h.logs.String(); strings.Contains(logs, "the connection to the Git host failed") {
		t.Fatalf("the log blames the Git host for an error of the writer: %s", logs)
	}
}

// TestCallerEntryThatCannotBeAuditedStopsTheFetch checks that a fetch does
// not start when the entry of its caller cannot make a valid denial entry:
// the adapter could not record a refusal of that fetch.
func TestCallerEntryThatCannotBeAuditedStopsTheFetch(t *testing.T) {
	t.Parallel()

	host := serve(t, "example.com", goodScript()).givesToken()
	h := newHarness(t, local(host), host)

	entry := callerEntry()
	entry.Subject = ""

	_, _, err := h.adapter.For(entry).Fetch(t.Context(), request(testRepository, scriptedCommit()), failingWriter{})
	if !errors.Is(err, portsource.ErrInvalid) {
		t.Fatalf("Fetch with an entry with no subject = %v, want ErrInvalid", err)
	}

	if opens, reqs := h.conns.opens(), len(host.requests()); opens != 0 || reqs != 0 {
		t.Fatalf("the adapter opened %d connections of the forge and sent %d requests, want none", opens, reqs)
	}
}

// TestRepositoryAddressWithAQueryGetsNoToken checks that the adapter asks
// the forge for no token for an address that the git client then refuses.
func TestRepositoryAddressWithAQueryGetsNoToken(t *testing.T) {
	t.Parallel()

	host := serve(t, "example.com", goodScript()).givesToken()
	h := newHarness(t, local(host), host)

	for _, suffix := range []string{"?x=1", "?", "%2Egit"} {
		res := h.fetch(t.Context(), request(host.base+"/acme/infra"+suffix, scriptedCommit()))
		h.wantClass(t, res, classFailed)
	}

	if names, reqs := h.forge.tokenNames(), len(host.requests()); len(names) != 0 || reqs != 0 {
		t.Fatalf("the adapter asked for the tokens %q and sent %d requests, want none", names, reqs)
	}
}
