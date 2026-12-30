package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/callerror"
	"opendustpan.org/opendustpan/internal/callerror/callerrortest"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func TestTransport(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(transportHandler))
	t.Cleanup(srv.Close)

	tr, err := newTransport(srv.URL, tlspolicy.Policy{})
	if err != nil {
		t.Fatalf("newTransport: %v", err)
	}

	tr.client = callerror.NewClient(srv.Client().Transport, callTimeout)

	resp, err := tr.Do(t.Context(), &session.Request{
		Method: http.MethodPost, Path: "/runner/v1/session/renew", Body: nil,
		Header: map[string]string{"Dustpan-Release": "0.0.1"}, NewConn: false,
	})
	if err != nil || resp.Status != http.StatusServiceUnavailable || resp.RetryAfter.Seconds() != 7 {
		t.Fatalf("Do = %+v, %v; want 503 with a wait of 7s", resp, err)
	}

	// Each error is a safe one, with no text of the steps between.
	const notSent = "the request is not valid, so the client did not send it: the path "

	for path, want := range map[string]string{
		"/big":                       fmt.Sprintf("the answer is larger than the limit of %d bytes", maxAnswer),
		"/redirect":                  "the server answered a redirect",
		"//elsewhere.example.com/x":  notSent + `"//elsewhere.example.com/x"`,
		"relative?token=fake-secret": notSent + `"relative"`,
		"@evil/x":                    notSent + `"@evil/x"`,
	} {
		req := &session.Request{Method: http.MethodGet, Path: path, Body: nil, Header: nil, NewConn: false}

		resp, err := tr.Do(t.Context(), req)
		if err == nil {
			t.Errorf("Do(%q) = %+v, want an error", path, resp)

			continue
		}

		if _, ok := errors.AsType[session.SafeError](err); !ok || err.Error() != want {
			t.Errorf("Do(%q) = %T %v, want a safe error with the text %q", path, err, err, want)
		}
	}

	for _, base := range []string{"http://dustpan.example.com", "dustpan.example.com", "https://"} {
		if _, err := newTransport(base, tlspolicy.Policy{}); err == nil {
			t.Errorf("newTransport(%q) = nil error", base)
		}
	}
}

// errFile is the error of a local file that quotes a secret.
var errFile = errors.New("cannot use the file fake-secret")

// failingSink is a writer that fails with errFile.
type failingSink struct{}

func (failingSink) Write([]byte) (int, error) { return 0, errFile }

// TestStreamGivesSafeErrors checks the text of each failure of a stream.
//
// Guards under test: Safe in Stream, and the errors of the transfer.
func TestStreamGivesSafeErrors(t *testing.T) {
	t.Parallel()

	tr := streamTransport(t)

	for name, tc := range map[string]struct {
		path string
		sink io.Writer
		want string
	}{
		"longer than the limit": {"/plan", io.Discard, "the answer is larger than the limit of 3 bytes"},
		"redirect":              {"/redirect", io.Discard, "the server answered a redirect"},
		"another host": {
			"//elsewhere.example.com/x?token=fake-secret", io.Discard,
			`the request is not valid, so the client did not send it: the path "//elsewhere.example.com/x"`,
		},
		"sink": {"/plan", failingSink{}, callerror.Unknown},
	} {
		resp, err := tr.Stream(t.Context(), &session.StreamRequest{
			Request: session.Request{Method: http.MethodGet, Path: tc.path, Body: nil, Header: nil, NewConn: false},
			Body:    nil, Size: 0, Sink: tc.sink, SinkMax: 3,
		})
		if err == nil {
			t.Errorf("%s: Stream = %+v, want an error", name, resp)

			continue
		}

		if _, ok := errors.AsType[session.SafeError](err); !ok || err.Error() != tc.want {
			t.Errorf("%s: Stream = %T %v, want a safe error with the text %q", name, err, err, tc.want)
		}
	}
}

// TestAnUploadNamesTheLocalFault checks an upload whose file cannot be read, or is
// shorter than its size: the text does not blame the server or a proxy.
func TestAnUploadNamesTheLocalFault(t *testing.T) {
	t.Parallel()

	const want = "the client could not read the content to send"

	tr := streamTransport(t)

	for name, tc := range map[string]struct {
		content io.Reader
		cause   error
	}{
		"unreadable": {iotest.ErrReader(errFile), errFile},
		"short":      {strings.NewReader("plan"), io.ErrUnexpectedEOF},
	} {
		resp, err := tr.Stream(t.Context(), &session.StreamRequest{
			Request: session.Request{Method: http.MethodPut, Path: "/upload", Body: nil, Header: nil, NewConn: false},
			Body:    tc.content, Size: 6, Sink: nil, SinkMax: 0,
		})
		if err == nil {
			t.Errorf("%s: Stream = %+v, want an error", name, resp)

			continue
		}

		if err.Error() != want || !errors.Is(err, tc.cause) {
			t.Errorf("%s: Stream = %v, want %q with its cause", name, err, want)
		}
	}
}

// TestStreamQuotesNoBrokenAnswer streams from each hostile peer into a sink.
func TestStreamQuotesNoBrokenAnswer(t *testing.T) {
	t.Parallel()

	callerrortest.Run(t, func(t *testing.T, peer *callerrortest.Peer) string {
		t.Helper()

		tr, err := newTransport(peer.URL, tlspolicy.Policy{})
		if err != nil {
			t.Fatal(err)
		}

		tr.tr.TLSClientConfig.RootCAs = peer.Roots
		t.Cleanup(tr.tr.CloseIdleConnections)

		_, err = tr.Stream(t.Context(), &session.StreamRequest{
			Request: session.Request{
				Method: http.MethodPut, Path: "/plan", Body: nil, Header: map[string]string{"Proof": peer.Secret},
				NewConn: false,
			},
			Body: strings.NewReader("a plan"), Size: 6, Sink: io.Discard, SinkMax: maxAnswer,
		})
		if err == nil {
			t.Fatal("Stream gives no error")
		}

		return err.Error()
	})
}

// TestTheTransportQuotesNoProxyStatus checks that the transport of the launcher
// keeps only the number of a proxy that refuses a call. The proxy sends the text of
// a TLS version failure, which must not select the advice to allow TLS 1.2.
//
// Guard under test: the hook of the transport. Without it, the error has the text
// for an unknown failure.
func TestTheTransportQuotesNoProxyStatus(t *testing.T) {
	t.Parallel()

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("take the connection: %v", err)

			return
		}

		_, err = io.WriteString(conn, "HTTP/1.1 407 tls: protocol version not supported\r\n\r\n")
		if err = errors.Join(err, conn.Close()); err != nil {
			t.Errorf("answer the CONNECT: %v", err)
		}
	}))
	t.Cleanup(proxy.Close)

	tr, err := newTransport("https://server.example", tlspolicy.Policy{})
	if err != nil {
		t.Fatal(err)
	}

	want := "the proxy refused the connection with the status 407: check the user and the password of the proxy"

	// The second transport sends each request on a new connection.
	for i, transport := range []*http.Transport{tr.tr, tr.onceTr} {
		transport.Proxy = func(*http.Request) (*url.URL, error) { return url.Parse(proxy.URL) }

		_, err = tr.Do(t.Context(), &session.Request{
			Method: http.MethodGet, Path: "/", Body: nil, Header: nil, NewConn: i == 1,
		})
		if err == nil || err.Error() != want {
			t.Errorf("Do with a new connection %t = %v, want %q", i == 1, err, want)
		}
	}
}

// TestRetryAfterCap checks the wait that the transport reads from a
// Retry-After header. A wait above maxRetryAfter gives the cap, also a value
// that overflows the parser. A missing or negative value gives 0.
func TestRetryAfterCap(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(transportHandler))
	t.Cleanup(srv.Close)

	tr, err := newTransport(srv.URL, tlspolicy.Policy{})
	if err != nil {
		t.Fatalf("newTransport: %v", err)
	}

	tr.client = callerror.NewClient(srv.Client().Transport, callTimeout)

	cases := []struct {
		path string
		want time.Duration
	}{
		{"/retry/far", maxRetryAfter},
		{"/retry/overflow", maxRetryAfter},
		{"/retry/at-cap", maxRetryAfter},
		{"/retry/short", 5 * time.Second},
		{"/retry/negative", 0},
		{"/retry/negative-overflow", 0},
		{"/retry/bad", 0},
		{"/retry/none", 0},
	}

	for _, tc := range cases {
		resp, err := tr.Do(t.Context(), &session.Request{
			Method: http.MethodPost, Path: tc.path, Body: nil,
			Header: map[string]string{"Dustpan-Release": "0.0.1"}, NewConn: false,
		})
		if err != nil {
			t.Fatalf("Do(%q): %v", tc.path, err)
		}

		if resp.RetryAfter != tc.want {
			t.Errorf("Do(%q).RetryAfter = %s, want %s", tc.path, resp.RetryAfter, tc.want)
		}
	}
}

// retryHeader returns the Retry-After value of a path of TestRetryAfterCap,
// and whether the path is one of them. An empty value sends no header.
func retryHeader(path string) (string, bool) {
	switch path {
	case "/retry/far":
		return "86400", true
	case "/retry/overflow":
		return "99999999999999999999", true
	case "/retry/at-cap":
		return "30", true
	case "/retry/short":
		return "5", true
	case "/retry/negative":
		return "-5", true
	case "/retry/negative-overflow":
		return "-99999999999999999999", true
	case "/retry/bad":
		return "soon", true
	case "/retry/none":
		return "", true
	default:
		return "", false
	}
}

// transportHandler answers the paths of TestTransport: a redirect, an answer
// above the cap, and 503 with a Retry-After for a call with the release. The
// paths of TestRetryAfterCap answer 503 with the header of retryHeader.
func transportHandler(w http.ResponseWriter, r *http.Request) {
	if value, ok := retryHeader(r.URL.Path); ok {
		if value != "" {
			w.Header().Set("Retry-After", value)
		}

		w.WriteHeader(http.StatusServiceUnavailable)

		return
	}

	switch r.URL.Path {
	case "/redirect":
		http.Redirect(w, r, "https://elsewhere.example.com/", http.StatusFound)
	case "/big":
		if _, err := w.Write(bytes.Repeat([]byte("x"), maxAnswer+1)); err != nil {
			return
		}
	default:
		if r.Header.Get("Dustpan-Release") != "0.0.1" {
			w.WriteHeader(http.StatusBadRequest)

			return
		}

		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusServiceUnavailable)
	}
}

// streamHandler answers the paths of TestTransportStreams.
func streamHandler(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/upload":
		body, err := io.ReadAll(r.Body)
		if err != nil || r.ContentLength != int64(len(body)) {
			w.WriteHeader(http.StatusBadRequest)

			return
		}

		w.Header().Set("Retry-After", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusNoContent)
	case "/refused":
		w.WriteHeader(http.StatusConflict)

		if _, err := w.Write([]byte("refused")); err != nil {
			return
		}
	case "/short":
		// The answer ends before its length: the connection closes.
		w.Header().Set("Content-Length", "10")

		if _, err := w.Write([]byte("plan")); err != nil {
			return
		}
	case "/redirect":
		http.Redirect(w, r, "https://elsewhere.example.com/", http.StatusFound)
	default:
		if _, err := w.Write([]byte("plan")); err != nil {
			return
		}
	}
}

// streamTransport returns a transport to a server with streamHandler.
func streamTransport(t *testing.T) *httpTransport {
	t.Helper()

	srv := httptest.NewTLSServer(http.HandlerFunc(streamHandler))
	t.Cleanup(srv.Close)

	tr, err := newTransport(srv.URL, tlspolicy.Policy{})
	if err != nil {
		t.Fatalf("newTransport: %v", err)
	}

	tr.stream = callerror.NewClient(srv.Client().Transport, streamTimeout)

	return tr
}

// TestTransportUploads checks that an upload has its exact length.
func TestTransportUploads(t *testing.T) {
	t.Parallel()

	tr := streamTransport(t)

	for _, content := range []string{"", "a plan"} {
		resp, serr := tr.Stream(t.Context(), &session.StreamRequest{
			Request: session.Request{Method: http.MethodPut, Path: "/upload", Body: nil, Header: nil, NewConn: false},
			Body:    strings.NewReader(content), Size: int64(len(content)), Sink: nil, SinkMax: 0,
		})
		if serr != nil || resp.Status != http.StatusNoContent ||
			resp.RetryAfter != time.Duration(len(content))*time.Second {
			t.Errorf("upload of %q = %+v, %v, want 204 and the length", content, resp, serr)
		}
	}
}

// TestTransportDownloads checks that a download writes at most its limit and
// fails for a longer or a shorter answer, and that a refusal writes nothing.
func TestTransportDownloads(t *testing.T) {
	t.Parallel()

	tr := streamTransport(t)

	cases := []struct {
		path  string
		limit int64
		ok    bool
		sink  string
	}{
		{"/plan", 4, true, "plan"},
		{"/plan", 9, true, "plan"},
		{"/plan", 3, false, "pla"},
		{"/short", 10, false, "plan"},
		{"/redirect", 4, false, ""},
		{"//elsewhere.example.com/x", 4, false, ""},
	}

	for _, tc := range cases {
		var sink bytes.Buffer

		resp, serr := tr.Stream(t.Context(), &session.StreamRequest{
			Request: session.Request{Method: http.MethodGet, Path: tc.path, Body: nil, Header: nil, NewConn: false},
			Body:    nil, Size: 0, Sink: &sink, SinkMax: tc.limit,
		})
		if (serr == nil) != tc.ok || sink.String() != tc.sink {
			t.Errorf(
				"download of %s = %+v, %v, sink %q; want ok %t, %q",
				tc.path,
				resp,
				serr,
				sink.String(),
				tc.ok,
				tc.sink,
			)
		}
	}

	var sink bytes.Buffer

	resp, err := tr.Stream(t.Context(), &session.StreamRequest{
		Request: session.Request{Method: http.MethodGet, Path: "/refused", Body: nil, Header: nil, NewConn: false},
		Body:    nil, Size: 0, Sink: &sink, SinkMax: 100,
	})
	if err != nil || resp.Status != http.StatusConflict || string(resp.Body) != "refused" || sink.Len() != 0 {
		t.Fatalf("refused download = %+v, %v, sink %q; want the body in the answer", resp, err, sink.String())
	}
}

// silentProxy forwards connections to a server until cut. After it, the existing
// connections carry no data in either direction, and new ones work.
type silentProxy struct {
	listener net.Listener
	target   string
	mu       sync.Mutex
	conns    []net.Conn
	cuts     []*atomic.Bool
}

// serve accepts connections until the listener closes.
func (p *silentProxy) serve(ctx context.Context) {
	for {
		in, err := p.listener.Accept()
		if err != nil {
			return
		}

		var dialer net.Dialer

		out, err := dialer.DialContext(ctx, "tcp", p.target)
		if err != nil {
			closeConn(in)

			return
		}

		cut := new(atomic.Bool)

		p.mu.Lock()
		p.conns = append(p.conns, in, out)
		p.cuts = append(p.cuts, cut)
		p.mu.Unlock()

		go forward(out, in, cut)
		go forward(in, out, cut)
	}
}

// forward copies src to dst, and drops the data after the cut.
func forward(dst, src net.Conn, cut *atomic.Bool) {
	buf := make([]byte, 32<<10)

	for {
		n, err := src.Read(buf)
		if err != nil {
			closeConn(dst)

			return
		}

		if !cut.Load() {
			if _, err := dst.Write(buf[:n]); err != nil {
				return
			}
		}
	}
}

// closeConn closes c. The other side can close it first, so an error says nothing.
func closeConn(c io.Closer) {
	if err := c.Close(); err != nil {
		return
	}
}

// cut drops the data of each connection that exists now.
func (p *silentProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()

	for _, c := range p.cuts {
		c.Store(true)
	}
}

// close ends the proxy and its connections.
func (p *silentProxy) close() {
	closeConn(p.listener)

	p.mu.Lock()
	defer p.mu.Unlock()

	for _, c := range p.conns {
		closeConn(c)
	}
}

// TestADeadConnectionIsReplaced checks that the transport leaves an HTTP/2
// connection that gives no answer, so that a later renewal reaches the server.
func TestADeadConnectionIsReplaced(t *testing.T) {
	t.Parallel()

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("protocol = %s, want HTTP/2", r.Proto)
		}

		w.WriteHeader(http.StatusNoContent)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	var lc net.ListenConfig

	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	proxy := &silentProxy{
		listener: listener, target: srv.Listener.Addr().String(), mu: sync.Mutex{}, conns: nil, cuts: nil,
	}
	t.Cleanup(proxy.close)

	go proxy.serve(t.Context())

	tr, err := newTransport("https://"+listener.Addr().String(), tlspolicy.Policy{})
	if err != nil {
		t.Fatalf("newTransport: %v", err)
	}

	ht := tr.tr
	t.Cleanup(ht.CloseIdleConnections)

	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	ht.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, ServerName: "example.com"}
	ht.Proxy = nil

	call := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), pingAfter+pingTimeout+time.Second)
		defer cancel()

		_, err := tr.Do(ctx, &session.Request{
			Method: http.MethodPost, Path: "/runner/v1/session/renew", Body: nil, Header: nil, NewConn: false,
		})

		return err
	}

	if err := call(); err != nil {
		t.Fatalf("the call before the cut: %v", err)
	}

	proxy.cut()

	if err := call(); err == nil {
		t.Fatal("the call on the dead connection succeeded")
	}

	if err := call(); err != nil {
		t.Fatalf("the next call = %v, want a new connection", err)
	}
}

// errStopHere ends a request before its dial.
var errStopHere = errors.New("the test ends the request here")

// timeLimit returns the time limit of the request that call sends through ht.
func timeLimit(ht *http.Transport, call func() error) (time.Duration, error) {
	limit := time.Duration(0)
	proxy := ht.Proxy
	ht.Proxy = func(r *http.Request) (*url.URL, error) {
		if at, ok := r.Context().Deadline(); ok {
			limit = time.Until(at)
		}

		return nil, errStopHere
	}

	defer func() { ht.Proxy = proxy }()

	err := call()

	return limit, err
}

// checkConnSettings checks that ht pings a silent connection and has the lowest TLS
// version of the policy.
func checkConnSettings(t *testing.T, name string, ht *http.Transport) {
	t.Helper()

	if h := ht.HTTP2; h == nil || h.SendPingTimeout != pingAfter || h.PingTimeout != pingTimeout {
		t.Errorf("%s: HTTP/2 settings = %+v, want a ping", name, h)
	}

	if c := ht.TLSClientConfig; c == nil || c.MinVersion != tls.VersionTLS13 {
		t.Errorf("%s: the lowest TLS version is not 1.3", name)
	}
}

// TestTransportLimits checks that each client of the transport has its time limit, pings a
// silent connection, and asks for the TLS version of the policy also for the connection to
// the server after a CONNECT.
func TestTransportLimits(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		tr, err := newTransport("https://dustpan.example.com", tlspolicy.Policy{})
		if err != nil {
			t.Fatalf("newTransport: %v", err)
		}

		do := func(newConn bool) func() error {
			return func() error {
				_, err := tr.Do(t.Context(), &session.Request{
					Method: http.MethodPost, Path: "/x", Body: nil, Header: nil, NewConn: newConn,
				})

				return err
			}
		}
		stream := func() error {
			_, err := tr.Stream(t.Context(), &session.StreamRequest{
				Request: session.Request{Method: http.MethodGet, Path: "/x", Body: nil, Header: nil, NewConn: false},
				Body:    nil, Size: 0, Sink: nil, SinkMax: 0,
			})

			return err
		}
		download := func() error {
			_, err := tr.Download(t.Context(), getFrom("/x"), io.Discard, 1)

			return err
		}

		for name, tc := range map[string]struct {
			ht   *http.Transport
			call func() error
			want time.Duration
		}{
			"client": {tr.tr, do(false), callTimeout},
			"once":   {tr.onceTr, do(true), callTimeout},
			"stream": {tr.tr, stream, streamTimeout},
			// Only the context ends a download: a large source needs more time than a call.
			"download": {tr.tr, download, 0},
		} {
			if got, err := timeLimit(tc.ht, tc.call); got != tc.want || err == nil {
				t.Errorf("%s: time limit = %s, %v, want %s and the error of the test", name, got, err, tc.want)
			}

			checkConnSettings(t, name, tc.ht)
		}
	})
}

// TestTransportNewConn checks that a request with NewConn makes a new CONNECT
// through the job proxy, and that the next request does not use its connection.
// A server with HTTP/2 shares one connection between requests, so it has a case
// of its own.
func TestTransportNewConn(t *testing.T) {
	t.Parallel()

	for name, h2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tr, conns := countingTransport(t, h2)

			for i, step := range []struct {
				newConn bool
				want    int64
			}{{false, 1}, {false, 1}, {true, 2}, {true, 3}, {false, 3}} {
				resp, err := tr.Do(t.Context(), &session.Request{
					Method: http.MethodPost, Path: "/x", Body: nil, Header: nil, NewConn: step.newConn,
				})
				if err != nil || resp.Status != http.StatusNoContent || conns.Load() != step.want {
					t.Fatalf(
						"request %d = %+v, %v after %d connections, want 204 after %d",
						i,
						resp,
						err,
						conns.Load(),
						step.want,
					)
				}
			}
		})
	}
}

// countingTransport returns a transport to a test server, and the number of
// connections that the server got.
func countingTransport(t *testing.T, h2 bool) (*httpTransport, *atomic.Int64) {
	t.Helper()

	conns := new(atomic.Int64)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.EnableHTTP2 = h2
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	tr, err := newTransport(srv.URL, tlspolicy.Policy{})
	if err != nil {
		t.Fatal(err)
	}

	tr.client = callerror.NewClient(trusting(t, tr.tr, srv), callTimeout)
	tr.once = callerror.NewClient(trusting(t, tr.onceTr, srv), callTimeout)

	return tr, conns
}

// trusting returns the transport of the client of srv, which trusts srv. It keeps the use of
// connections of own.
func trusting(t *testing.T, own *http.Transport, srv *httptest.Server) *http.Transport {
	t.Helper()

	of, ok := srv.Client().Transport.(*http.Transport)
	if !ok {
		t.Fatal("the transport of the test server has an unknown type")
	}

	out := of.Clone()
	out.DisableKeepAlives = own.DisableKeepAlives

	return out
}
