package gitwire_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/gitwire"
)

// seen is one request that a test Git host received.
type seen struct {
	method string
	path   string
	query  string
	header http.Header
	body   []byte
}

// gitServer is a test Git host with TLS that records each request.
type gitServer struct {
	srv *httptest.Server

	mu   sync.Mutex
	reqs []seen
}

// newGitServer serves handler with TLS. The handler gets each request after
// the server read and recorded its body.
func newGitServer(t *testing.T, handler http.HandlerFunc) *gitServer {
	t.Helper()

	g := &gitServer{srv: nil, mu: sync.Mutex{}, reqs: nil}
	g.srv = httptest.NewTLSServer(g.record(handler))
	t.Cleanup(g.srv.Close)

	return g
}

// record returns the handler that records each request and then calls next.
func (g *gitServer) record(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "read the body", http.StatusBadRequest)

			return
		}

		g.mu.Lock()
		g.reqs = append(g.reqs, seen{
			method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(), body: body,
		})
		g.mu.Unlock()

		next(w, r)
	}
}

// requests returns the requests that the server received.
func (g *gitServer) requests() []seen {
	g.mu.Lock()
	defer g.mu.Unlock()

	return append([]seen(nil), g.reqs...)
}

// host returns the host and the port of the server.
func (g *gitServer) host() string {
	return strings.TrimPrefix(g.srv.URL, "https://")
}

// request returns a valid request for the server, with the test credential
// for its host.
func (g *gitServer) request(t *testing.T, format gitwire.ObjectFormat) gitwire.Request {
	t.Helper()

	req := requestFor(t, format)
	req.Repository = g.srv.URL + "/acme/infra.git"
	req.Credential = testCredential(t, g.host())

	return req
}

// isDiscovery reports whether r is the first request of the smart HTTP
// transport.
func isDiscovery(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info/refs")
}

// serveGit returns a handler that answers the first request with advertBody
// and each other request with answerBody.
func serveGit(advertBody, answerBody string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if isDiscovery(r) {
			sendNow(w, typeAdvert, advertBody)

			return
		}

		sendNow(w, typeResult, answerBody)
	}
}

// noRedirect returns a copy of the client of g that follows no redirect, as
// the Doer of the server does.
func noRedirect(g *gitServer) *http.Client {
	c := *g.srv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return &c
}

// TestHTTPRequests checks the two requests that a Git host with TLS gets:
// the method, the path, the headers, the credential and the exact body.
func TestHTTPRequests(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		advert   string
		format   gitwire.ObjectFormat
		suffix   string
		withCred bool
		caps     string
	}{
		{
			"host with agent and object format", advertFor(gitwire.SHA1), gitwire.SHA1, "", true,
			pkt("agent=opendustpan\n") + pkt("object-format=sha1\n"),
		},
		{"host with neither", advert("fetch=shallow"), gitwire.SHA1, "", true, ""},
		{
			"SHA-256 host", advertFor(gitwire.SHA256), gitwire.SHA256, "", true,
			pkt("agent=opendustpan\n") + pkt("object-format=sha256\n"),
		},
		{"URL that ends with a slash", advert("fetch=shallow"), gitwire.SHA1, "/", true, ""},
		{"no credential", advert("fetch=shallow"), gitwire.SHA1, "", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			host := newGitServer(t, serveGit(tc.advert, packAnswer(minPack(tc.format))))
			req := host.request(t, tc.format)
			req.Repository += tc.suffix

			if !tc.withCred {
				req.Credential = nil
			}

			if out := fetchWith(t, newClient(t, host.srv.Client()), req); out.err != nil {
				t.Fatal(out.err)
			}

			reqs := host.requests()
			if len(reqs) != 2 {
				t.Fatalf("the Git host got %d requests, want 2", len(reqs))
			}

			checkDiscovery(t, reqs[0])
			checkUploadPack(t, reqs[1], pkt("command=fetch\n")+tc.caps+delim+pkt("no-progress\n")+pkt("ofs-delta\n")+
				pkt("want "+commitOf(tc.format)+"\n")+pkt("deepen 1\n")+pkt("done\n")+flush)

			for _, r := range reqs {
				checkCommonHeaders(t, r)
				checkCredential(t, r, req.Credential)
			}
		})
	}
}

func checkDiscovery(t *testing.T, r seen) {
	t.Helper()

	if r.method != http.MethodGet || r.path != "/acme/infra.git/info/refs" || r.query != "service=git-upload-pack" {
		t.Errorf("first request = %s %s?%s", r.method, r.path, r.query)
	}

	if got := r.header.Get("Accept"); got != typeAdvert {
		t.Errorf("Accept of the first request = %q", got)
	}

	if got, ok := r.header["Content-Type"]; ok {
		t.Errorf("Content-Type of the first request = %q, want none", got)
	}

	if len(r.body) != 0 {
		t.Errorf("the first request has a body of %d bytes", len(r.body))
	}
}

func checkUploadPack(t *testing.T, r seen, body string) {
	t.Helper()

	if r.method != http.MethodPost || r.path != "/acme/infra.git/git-upload-pack" || r.query != "" {
		t.Errorf("second request = %s %s?%s", r.method, r.path, r.query)
	}

	if got := r.header.Get("Accept"); got != typeResult {
		t.Errorf("Accept of the second request = %q", got)
	}

	if got := r.header.Get("Content-Type"); got != typeRequest {
		t.Errorf("Content-Type of the second request = %q", got)
	}

	if string(r.body) != body {
		t.Errorf("request body = %q, want %q", r.body, body)
	}
}

func checkCommonHeaders(t *testing.T, r seen) {
	t.Helper()

	if got := r.header.Values("Git-Protocol"); len(got) != 1 || got[0] != "version=2" {
		t.Errorf("Git-Protocol of %s = %q", r.method, got)
	}

	if got := r.header.Get("User-Agent"); !strings.HasPrefix(got, "git/") {
		t.Errorf("User-Agent of %s = %q, want the prefix git/", r.method, got)
	}
}

// checkCredential checks that r carries the test credential, one time, in
// the Basic form, when the request of the fetch has one, and no credential
// when it has none.
func checkCredential(t *testing.T, r seen, cred *gitwire.Credential) {
	t.Helper()

	if cred == nil {
		if got := r.header.Values("Authorization"); len(got) != 0 {
			t.Errorf("%s has %d Authorization headers, want none", r.method, len(got))
		}

		return
	}

	probe := new(http.Request)
	probe.Header = r.header

	user, secret, ok := probe.BasicAuth()
	if !ok || user != fakeUser || secret != fakeSecret() {
		t.Errorf("credential of %s: present %t, user %q, secret correct %t", r.method, ok, user,
			secret == fakeSecret())
	}

	if got := r.header.Values("Authorization"); len(got) != 1 {
		t.Errorf("%s has %d Authorization headers, want 1", r.method, len(got))
	}
}

// failAt returns a handler that answers with status and a body on the first
// request (stage "GET") or on the second request (stage "POST").
func failAt(stage string, status int, header http.Header, body string) http.HandlerFunc {
	ok := serveGit(advertFor(gitwire.SHA1), packAnswer(minPack(gitwire.SHA1)))

	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != stage {
			ok(w, r)

			return
		}

		maps.Copy(w.Header(), header)
		w.WriteHeader(status)
		writeBody(w, body)
	}
}

// stages are the two requests of a fetch.
func stages() []string {
	return []string{http.MethodGet, http.MethodPost}
}

// TestHTTPStatus checks that each HTTP status other than 200 is a
// *StatusError with the code, and that the error repeats no byte of the
// body of the Git host.
func TestHTTPStatus(t *testing.T) {
	t.Parallel()

	const marker = "body-marker-of-the-git-host"

	for _, stage := range stages() {
		for _, status := range []int{201, 202, 204, 206, 400, 401, 403, 404, 407, 410, 429, 500, 502, 503} {
			t.Run(fmt.Sprintf("%s %d", stage, status), func(t *testing.T) {
				t.Parallel()

				// The body is a valid answer, so only the status check
				// refuses it.
				body := validAnswer(stage)
				if status != http.StatusNoContent {
					body += marker
				}

				host := newGitServer(t, failAt(stage, status, http.Header{
					"Content-Type":     {answerType(stage)},
					"Www-Authenticate": {`Basic realm="` + marker + `"`},
					"Retry-After":      {"1"},
				}, body))
				out := fetchWith(t, newClient(t, noRedirect(host)), host.request(t, gitwire.SHA1))

				assertStatus(t, out.err, status)

				if strings.Contains(out.err.Error(), marker) || len(out.written) != 0 {
					t.Fatalf("Fetch = %v with %d bytes written: it used the body of a status %d", out.err,
						len(out.written), status)
				}
			})
		}
	}
}

// answerType returns the content type of the answer to the request of
// stage.
func answerType(stage string) string {
	if stage == http.MethodPost {
		return typeResult
	}

	return typeAdvert
}

// validAnswer returns a valid body of the answer to the request of stage.
func validAnswer(stage string) string {
	if stage == http.MethodPost {
		return packAnswer(minPack(gitwire.SHA1))
	}

	return advertFor(gitwire.SHA1)
}

// assertStatus fails the test when err is not a *StatusError with the code
// status, or is also an error of another class.
func assertStatus(t *testing.T, err error, status int) {
	t.Helper()

	var statusErr *gitwire.StatusError
	if !errors.As(err, &statusErr) || statusErr.Code != status {
		t.Fatalf("Fetch = %v, want the status %d", err, status)
	}

	for _, class := range errorClasses() {
		if errors.Is(err, class) {
			t.Fatalf("Fetch = %v, which is a status error and also %v", err, class)
		}
	}
}

// redirectCodes are the HTTP statuses that the client must take as a
// redirect.
func redirectCodes() []int {
	return []int{300, 301, 302, 303, 304, 305, 307, 308, 399}
}

// TestRedirectNotFollowed checks that a redirect is ErrRedirect with a Doer
// that follows none, and that the address of the redirect gets no request.
func TestRedirectNotFollowed(t *testing.T) {
	t.Parallel()

	for _, stage := range stages() {
		for _, status := range redirectCodes() {
			t.Run(fmt.Sprintf("%s %d", stage, status), func(t *testing.T) {
				t.Parallel()

				other := newGitServer(t, serveGit(advertFor(gitwire.SHA1), packAnswer(minPack(gitwire.SHA1))))
				body := validAnswer(stage)

				// The redirect has a valid answer as its body, so only
				// the check of the status refuses it.
				host := newGitServer(t, failAt(stage, status, http.Header{
					"Location":     {other.srv.URL + "/acme/infra.git/info/refs?service=git-upload-pack"},
					"Content-Type": {answerType(stage)},
				}, body))

				out := fetchWith(t, newClient(t, noRedirect(host)), host.request(t, gitwire.SHA1))

				assertClass(t, out.err, gitwire.ErrRedirect)

				if got := other.requests(); len(got) != 0 {
					t.Fatalf("the address of the redirect got %d requests", len(got))
				}

				if len(out.written) != 0 {
					t.Fatalf("the writer got %d bytes of a redirect", len(out.written))
				}
			})
		}
	}
}

// redirectTo returns a handler that sends the request of stage to the same
// path of target with status, and answers each other request.
func redirectTo(stage string, status int, target string) http.HandlerFunc {
	ok := serveGit(advertFor(gitwire.SHA1), packAnswer(minPack(gitwire.SHA1)))

	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != stage {
			ok(w, r)

			return
		}

		w.Header().Set("Location", target+r.URL.RequestURI())
		w.WriteHeader(status)
	}
}

// followTo returns a client that trusts the test certificate, follows each
// redirect, and connects to the server other for the host name
// "example.com", which the test certificate names.
func followTo(t *testing.T, host, other *gitServer) *http.Client {
	t.Helper()

	base, ok := host.srv.Client().Transport.(*http.Transport)
	if !ok {
		t.Fatal("the client of the test server has no *http.Transport")
	}

	transport := base.Clone()
	dialer := new(net.Dialer)
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "example.com:") {
			addr = other.host()
		}

		return dialer.DialContext(ctx, network, addr)
	}

	t.Cleanup(transport.CloseIdleConnections)

	client := new(http.Client)
	client.Transport = transport

	return client
}

// TestRedirectFollowed checks the client with a Doer that does follow a
// redirect to another host: the answer of the other host is ErrRedirect, the
// client reads no byte of it, and the other host never gets the credential.
func TestRedirectFollowed(t *testing.T) {
	t.Parallel()

	for _, stage := range stages() {
		for _, status := range []int{301, 302, 303, 307, 308} {
			t.Run(fmt.Sprintf("%s %d", stage, status), func(t *testing.T) {
				t.Parallel()

				checkFollowedRedirect(t, stage, status)
			})
		}
	}
}

func checkFollowedRedirect(t *testing.T, stage string, status int) {
	t.Helper()

	// The other host gives a valid answer to each request, so only the
	// check of the origin refuses it.
	other := newGitServer(t, serveGit(advertFor(gitwire.SHA1), packAnswer(minPack(gitwire.SHA1))))

	_, port, err := net.SplitHostPort(other.host())
	if err != nil {
		t.Fatal(err)
	}

	host := newGitServer(t, redirectTo(stage, status, "https://example.com:"+port))
	out := fetchWith(t, newClient(t, followTo(t, host, other)), host.request(t, gitwire.SHA1))

	assertClass(t, out.err, gitwire.ErrRedirect)

	if len(out.written) != 0 {
		t.Fatalf("the writer got %d bytes from the address of the redirect", len(out.written))
	}

	// The client refuses the redirect before the second request, so the
	// address of the redirect gets no request and no credential.
	if reqs := other.requests(); len(reqs) != 0 {
		t.Fatalf("the address of the redirect got %d requests, want none", len(reqs))
	}
}

// TestRedirectToSameHostOtherPath checks that the client refuses also an
// answer of its own host when the answer came from another path.
func TestRedirectToSameHostOtherPath(t *testing.T) {
	t.Parallel()

	var host *gitServer

	ok := serveGit(advertFor(gitwire.SHA1), packAnswer(minPack(gitwire.SHA1)))
	host = newGitServer(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/acme/") {
			w.Header().Set("Location", host.srv.URL+"/moved/acme/infra.git/info/refs?service=git-upload-pack")
			w.WriteHeader(http.StatusTemporaryRedirect)

			return
		}

		ok(w, r)
	})

	out := fetchWith(t, newClient(t, host.srv.Client()), host.request(t, gitwire.SHA1))

	assertClass(t, out.err, gitwire.ErrRedirect)

	if len(out.written) != 0 {
		t.Fatalf("the writer got %d bytes", len(out.written))
	}
}

var errDial = errors.New("dial refused by the outbound rules")

// refusingDoer is a Doer that sends no request.
type refusingDoer struct{}

func (refusingDoer) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errDial
}

// TestDoerError checks that the error of the Doer reaches the caller.
func TestDoerError(t *testing.T) {
	t.Parallel()

	out := fetch(t, refusingDoer{}, requestFor(t, gitwire.SHA1))
	if !errors.Is(out.err, errDial) || errors.Is(out.err, gitwire.ErrStalled) {
		t.Fatalf("Fetch = %v, want the error of the Doer", out.err)
	}
}

// stallServer returns a Git host whose handler can wait until the test
// ends.
func stallServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, wait func())) *gitServer {
	t.Helper()

	release := make(chan struct{})

	host := newGitServer(t, func(w http.ResponseWriter, r *http.Request) {
		// The wait ends only with the test. A wait that also ends when the
		// server sees the end of the request can let the server answer
		// before the client sees its own deadline.
		handler(w, r, func() { <-release })
	})

	// This cleanup runs before the close of the server, which waits for
	// each handler.
	t.Cleanup(func() { close(release) })

	return host
}

// sendNow writes the headers and body to the client at once.
func sendNow(w http.ResponseWriter, contentType, body string) {
	w.Header().Set("Content-Type", contentType)
	writeBody(w, body)
}

// writeBody writes body to the client at once. A client that went away is
// not an error of the test.
func writeBody(w http.ResponseWriter, body string) {
	if _, err := io.WriteString(w, body); err != nil {
		return
	}

	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// pause waits for d. The idle time of the client is a timer of the runtime,
// so a test of it must let that time pass.
func pause(d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()

	<-timer.C
}

// TestStalledHost checks that a Git host that stops to send gets ErrStalled
// after the idle time of the client, at each point of the fetch.
func TestStalledHost(t *testing.T) {
	t.Parallel()

	pack := packOf(5000)
	advertBody := advertFor(gitwire.SHA1)
	answer := packAnswer(pack)

	for _, tc := range []struct {
		name string
		// stage is the request that stalls, and sent is the part of its
		// answer that the host sends before it stalls. No part means no
		// header.
		stage   string
		headers bool
		sent    string
		written int
	}{
		{"no answer to the first request", http.MethodGet, false, "", 0},
		{"headers of the first answer only", http.MethodGet, true, "", 0},
		{"a part of the advertisement", http.MethodGet, true, advertBody[:20], 0},
		{"the advertisement with no flush", http.MethodGet, true, strings.TrimSuffix(advertBody, flush), 0},
		{"no answer to the second request", http.MethodPost, false, "", 0},
		{"headers of the second answer only", http.MethodPost, true, "", 0},
		{"a part of the section", http.MethodPost, true, answer[:6], 0},
		{"a part of the pack", http.MethodPost, true, pkt("packfile\n") + band(1, pack[:1000]) + "13", 1000},
		{"the pack with no flush", http.MethodPost, true, strings.TrimSuffix(answer, flush), len(pack)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			host := stallServer(t, func(w http.ResponseWriter, r *http.Request, wait func()) {
				if r.Method != tc.stage {
					sendNow(w, typeAdvert, advertBody)

					return
				}

				if tc.headers {
					sendNow(w, answerType(tc.stage), tc.sent)
				}

				wait()
			})

			checkStall(t, host, tc.written)
		})
	}
}

// checkStall fetches from host, which stalls, with a short idle time. The
// fetch must end with ErrStalled long before the deadline of the test.
func checkStall(t *testing.T, host *gitServer, written int) {
	t.Helper()

	client, err := gitwire.NewClient(host.srv.Client(), 150*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	var w strings.Builder

	res, err := client.Fetch(ctx, host.request(t, gitwire.SHA1), &w)

	assertClass(t, err, gitwire.ErrStalled)
	assertNoSecret(t, err)

	// The idle time ended the fetch, and not the much longer deadline of the
	// test.
	if ctx.Err() != nil {
		t.Fatalf("the deadline of the test ended the fetch before the idle time of 150ms: %v", err)
	}

	if res.Size != 0 || res.SHA256 != "" || w.Len() != written {
		t.Fatalf("Fetch = %+v with %d bytes written, want the zero result and %d bytes", res, w.Len(), written)
	}
}

// slowWriter sleeps on each Write.
type slowWriter struct {
	sleep time.Duration
	got   int
	calls int
}

func (w *slowWriter) Write(p []byte) (int, error) {
	pause(w.sleep)

	w.got += len(p)
	w.calls++

	return len(p), nil
}

// TestSlowWriterIsNotAStall checks that the idle time counts only the wait
// for the Git host: a writer that is slower than the idle time on each
// Write does not stop the fetch.
func TestSlowWriterIsNotAStall(t *testing.T) {
	t.Parallel()

	const idle = 300 * time.Millisecond

	pack := packOf(4 * (maxData - 1))
	host := newGitServer(t, serveGit(advertFor(gitwire.SHA1), packAnswer(pack)))

	client, err := gitwire.NewClient(host.srv.Client(), idle)
	if err != nil {
		t.Fatal(err)
	}

	w := &slowWriter{sleep: idle + idle/2, got: 0, calls: 0}

	res, err := client.Fetch(t.Context(), host.request(t, gitwire.SHA1), w)
	if err != nil {
		t.Fatalf("Fetch with a slow writer = %v", err)
	}

	if res.Size != int64(len(pack)) || w.got != len(pack) || w.calls < 4 {
		t.Fatalf("Fetch = size %d; the writer got %d bytes in %d calls, want %d bytes in 4 calls or more",
			res.Size, w.got, w.calls, len(pack))
	}
}

// TestSlowHostIsNotAStall checks that the idle time is the time with no
// byte, not the time of the fetch: a Git host that sends one small packet
// at a time, for longer than the idle time in total, is not stalled.
func TestSlowHostIsNotAStall(t *testing.T) {
	t.Parallel()

	// The gaps take more than the idle time in total, and each gap is far
	// below it.
	const (
		idle  = 2 * time.Second
		gap   = 150 * time.Millisecond
		steps = 15
	)

	pack := packOf(steps * 10)

	host := newGitServer(t, func(w http.ResponseWriter, r *http.Request) {
		if isDiscovery(r) {
			sendNow(w, typeAdvert, advertFor(gitwire.SHA1))

			return
		}

		sendNow(w, typeResult, pkt("packfile\n"))

		for i := range steps {
			pause(gap)
			sendNow(w, typeResult, band(2, "wait\n")+band(1, pack[i*10:(i+1)*10]))
		}

		sendNow(w, typeResult, flush)
	})

	client, err := gitwire.NewClient(host.srv.Client(), idle)
	if err != nil {
		t.Fatal(err)
	}

	out := fetchWith(t, client, host.request(t, gitwire.SHA1))
	if out.err != nil || len(out.written) != len(pack) {
		t.Fatalf("Fetch from a slow host = %v with %d bytes", out.err, len(out.written))
	}
}

// cancelWriter cancels the fetch on its first Write.
type cancelWriter struct {
	cancel context.CancelFunc
	got    int
}

func (w *cancelWriter) Write(p []byte) (int, error) {
	w.got += len(p)
	w.cancel()

	return len(p), nil
}

// TestCancelDuringPack cancels the context of the fetch after the first
// part of the pack. The error is the error of the context, not a stall.
func TestCancelDuringPack(t *testing.T) {
	t.Parallel()

	pack := packOf(5000)

	host := stallServer(t, func(w http.ResponseWriter, r *http.Request, wait func()) {
		if isDiscovery(r) {
			sendNow(w, typeAdvert, advertFor(gitwire.SHA1))

			return
		}

		sendNow(w, typeResult, pkt("packfile\n")+band(1, pack[:1000]))
		wait()
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	w := &cancelWriter{cancel: cancel, got: 0}

	res, err := newClient(t, host.srv.Client()).Fetch(ctx, host.request(t, gitwire.SHA1), w)
	if !errors.Is(err, context.Canceled) || errors.Is(err, gitwire.ErrStalled) {
		t.Fatalf("Fetch after a cancel = %v, want context.Canceled and no stall", err)
	}

	assertNoSecret(t, err)

	if res.Size != 0 || w.got != 1000 {
		t.Fatalf("Fetch = %+v with %d bytes written, want the zero result and 1000 bytes", res, w.got)
	}
}

// TestCanceledBeforeFetch checks a context that is done before the fetch,
// and a deadline that ends in the fetch: each is the error of the context.
func TestCanceledBeforeFetch(t *testing.T) {
	t.Parallel()

	t.Run("canceled", func(t *testing.T) {
		t.Parallel()

		host := newGitServer(t, serveGit(advertFor(gitwire.SHA1), packAnswer(minPack(gitwire.SHA1))))

		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := newClient(t, host.srv.Client()).Fetch(ctx, host.request(t, gitwire.SHA1), io.Discard)
		if !errors.Is(err, context.Canceled) || errors.Is(err, gitwire.ErrStalled) {
			t.Fatalf("Fetch with a canceled context = %v", err)
		}

		assertNoSecret(t, err)
	})

	t.Run("deadline", func(t *testing.T) {
		t.Parallel()

		host := stallServer(t, func(_ http.ResponseWriter, _ *http.Request, wait func()) { wait() })

		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()

		_, err := newClient(t, host.srv.Client()).Fetch(ctx, host.request(t, gitwire.SHA1), io.Discard)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, gitwire.ErrStalled) {
			t.Fatalf("Fetch after the deadline = %v", err)
		}

		assertNoSecret(t, err)
	})
}
