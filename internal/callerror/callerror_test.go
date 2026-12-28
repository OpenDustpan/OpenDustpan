package callerror_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"opendustpan.org/opendustpan/internal/callerror"
	"opendustpan.org/opendustpan/internal/callerror/callerrortest"
	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// TestClientErrorsHoldNoByteOfThePeer calls each hostile peer with the secret in
// the URL too.
func TestClientErrorsHoldNoByteOfThePeer(t *testing.T) {
	t.Parallel()

	callerrortest.Run(t, func(t *testing.T, peer *callerrortest.Peer) string {
		t.Helper()

		tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: peer.Roots}}
		t.Cleanup(tr.CloseIdleConnections)

		target := peer.URL + "/?token=" + peer.Secret

		resp, err := callerror.NewClient(tr, time.Minute).Do(t.Context(), http.MethodGet, target, nil, http.NoBody)
		if err != nil {
			return err.Error()
		}

		// No join here: the error of the body itself must be safe.
		_, err = io.Copy(io.Discard, resp.Body)
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Errorf("close the body: %v", closeErr)
		}

		if err == nil {
			t.Fatal("the read of the body gives no error")
		}

		return err.Error()
	})
}

// TestDoSizedNamesTheLength sends a content that net/http cannot measure. The
// request names its length, also for a content with no byte.
//
// Guards under test: the length and http.NoBody in DoSized.
func TestDoSizedNamesTheLength(t *testing.T) {
	t.Parallel()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request: %v", err)
		}

		w.Header().Set("Got", fmt.Sprintf("%d %v %q", r.ContentLength, r.TransferEncoding, body))
	}))
	t.Cleanup(srv.Close)

	client := callerror.NewClient(srv.Client().Transport, time.Minute)

	for content, want := range map[string]string{"": `0 [] ""`, "a plan": `6 [] "a plan"`} {
		resp, err := client.DoSized(t.Context(), http.MethodPut, srv.URL, nil, callerror.Content{
			Reader: strings.NewReader(content), Size: int64(len(content)),
		})
		if err != nil {
			t.Fatal(err)
		}

		if err = resp.Body.Close(); err != nil {
			t.Error(err)
		}

		if got := resp.Header.Get("Got"); got != want {
			t.Errorf("the server got %q, want %q", got, want)
		}
	}

	resp, err := client.DoSized(t.Context(), http.MethodPut, "https://host/%zz?token=fake-secret", nil,
		callerror.Content{Reader: nil, Size: 0})
	if err == nil {
		t.Fatal(resp.Body.Close())
	}

	if !errors.Is(err, callerror.ErrNotSent) || strings.Contains(err.Error(), "fake-secret") {
		t.Errorf("DoSized = %v, want ErrNotSent with no text of the target", err)
	}
}

// TestDoSizedRefusesARedirect sends a content that net/http cannot send again, so
// net/http gives the redirect to the client as an answer.
//
// Guard under test: redirects in the send of a Client.
func TestDoSizedRefusesARedirect(t *testing.T) {
	t.Parallel()

	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		srv := httptest.NewTLSServer(http.RedirectHandler("https://elsewhere.example.com/", status))
		t.Cleanup(srv.Close)

		content := callerror.Content{Reader: strings.NewReader("a plan"), Size: 6}

		resp, err := callerror.NewClient(srv.Client().Transport, time.Minute).
			DoSized(t.Context(), http.MethodPut, srv.URL, nil, content)
		if err == nil {
			t.Fatalf("DoSized = %s, %v, want ErrRedirect", resp.Status, resp.Body.Close())
		}

		if !errors.Is(err, callerror.ErrRedirect) {
			t.Errorf("DoSized with %d = %v, want ErrRedirect", status, err)
		}
	}
}

// errFile is the error of a local file that quotes a secret.
var errFile = errors.New("cannot read the file fake-secret")

// refusesTheBody is a transport to a server that answers 400 to a broken body. It
// always gives that answer. net/http gives either the answer or the error of the
// body.
type refusesTheBody struct{ t *testing.T }

func (r refusesTheBody) RoundTrip(req *http.Request) (*http.Response, error) {
	if _, err := io.Copy(io.Discard, io.LimitReader(req.Body, req.ContentLength)); err == nil {
		r.t.Error("the read of the content gives no error")
	}

	var resp http.Response

	resp.StatusCode, resp.Body, resp.Request = http.StatusBadRequest, http.NoBody, req

	return &resp, nil
}

// TestABrokenContentWinsOverTheAnswer sends a content that breaks, and the server
// answers. The error names the fault of this side.
//
// Guards under test: the check of the content in DoSized, and the size in Read.
func TestABrokenContentWinsOverTheAnswer(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		content io.Reader
		cause   error
	}{
		"first byte": {iotest.ErrReader(errFile), errFile},
		"later byte": {io.MultiReader(strings.NewReader("a p"), iotest.ErrReader(errFile)), errFile},
		"short file": {strings.NewReader("a p"), io.ErrUnexpectedEOF},
	} {
		resp, err := callerror.NewClient(refusesTheBody{t}, time.Minute).
			DoSized(t.Context(), http.MethodPut, "https://dustpan.example.com", nil,
				callerror.Content{Reader: tc.content, Size: 6})
		if err == nil {
			t.Errorf("%s: DoSized = %d, %v, want an error", name, resp.StatusCode, resp.Body.Close())

			continue
		}

		if !errors.Is(err, callerror.ErrContent) || !errors.Is(err, tc.cause) ||
			err.Error() != callerror.ErrContent.Error() {
			t.Errorf("%s: DoSized = %v, want %q with its cause", name, err, callerror.ErrContent)
		}
	}
}

// failingBody is a body whose read and close fail with err.
type failingBody struct{ err error }

func (b failingBody) Read([]byte) (int, error) { return 0, b.err }

func (b failingBody) Close() error { return b.err }

// oneAnswer is a transport with one answer.
type oneAnswer struct{ body io.ReadCloser }

func (a oneAnswer) RoundTrip(req *http.Request) (*http.Response, error) {
	var resp http.Response

	resp.StatusCode, resp.Body, resp.Request = http.StatusOK, a.body, req

	return &resp, nil
}

// TestTheBodyGivesSafeErrors checks the read and the close alone. A body that
// ends with an error that wraps io.EOF is not complete.
func TestTheBodyGivesSafeErrors(t *testing.T) {
	t.Parallel()

	secret := rand.Text()

	for name, cause := range map[string]error{
		"unknown": &quoting{secret, nil}, "wraps EOF": &quoting{secret, io.EOF},
	} {
		resp, err := callerror.NewClient(oneAnswer{failingBody{cause}}, time.Minute).
			Do(t.Context(), http.MethodGet, "https://dustpan.example.com", nil, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}

		_, readErr := io.ReadAll(resp.Body)
		for part, got := range map[string]error{"read": readErr, "close": resp.Body.Close()} {
			if got == nil || !errors.Is(got, cause) || callerrortest.Holds(got.Error(), secret) {
				t.Errorf("%s: %s = %v, want a safe error with the cause", name, part, got)
			}
		}
	}
}

// TestAClosedConnectionNamesThePeer checks the proxy and the server apart: each
// closes the connection with no answer.
func TestAClosedConnectionNamesThePeer(t *testing.T) {
	t.Parallel()

	const byServer = "the server closed the connection with no answer"

	for name, tc := range map[string]struct {
		proxied bool
		greets  string
		want    string
	}{
		"server":                            {false, "", byServer},
		"proxy":                             {true, "", callerror.ErrProxyClosed.Error()},
		"proxy in the middle of its answer": {true, "HTTP/1.1 200 OK\r\n", callerror.ErrProxyClosed.Error()},
		"server behind the proxy":           {true, "HTTP/1.1 200 OK\r\n\r\n", byServer},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			addr := closingPeer(t, tc.greets)
			tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13}}
			target := "http://" + addr

			if tc.proxied {
				tr.Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: addr})
				target = "https://dustpan.example.com"
			}

			resp, err := callerror.NewClient(tr, time.Minute).Do(t.Context(), http.MethodGet, target, nil, http.NoBody)
			if err == nil {
				t.Fatal(resp.Body.Close())
			}

			if err.Error() != tc.want {
				t.Errorf("Do = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestAProxyThatRefusesNamesTheStatus checks a proxy that quotes the request, with
// the password of the proxy, in the status text and in the header of its refusal.
//
// Guards under test: RefuseProxyStatus alone, and Safe above it.
func TestAProxyThatRefusesNamesTheStatus(t *testing.T) {
	t.Parallel()

	secret := rand.Text()

	for status, want := range map[string]string{
		"403": "the proxy refused the connection with the status 403",
		"407": "the proxy refused the connection with the status 407: check the user and the password of the proxy",
		"204": "the proxy refused the connection with the status 204",
	} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()

			addr := closingPeer(t, "HTTP/1.1 "+status+" tls: protocol version not supported "+secret+
				"\r\nProxy-Authenticate: "+secret+"\r\n\r\n")
			tr := &http.Transport{
				TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS13},
				Proxy:                  http.ProxyURL(&url.URL{Scheme: "http", Host: addr}),
				OnProxyConnectResponse: callerror.RefuseProxyStatus,
			}

			resp, err := callerror.NewClient(tr, time.Minute).
				Do(t.Context(), http.MethodGet, "https://dustpan.example.com", nil, http.NoBody)
			if err == nil {
				t.Fatal(resp.Body.Close())
			}

			if !errors.Is(err, callerror.ErrProxyRefused) || err.Error() != want {
				t.Errorf("Do = %v, want %q", err, want)
			}

			// The error of the hook holds no text of the proxy also with no Safe above it.
			if cause := errors.Unwrap(err); cause == nil || strings.Contains(cause.Error(), secret) {
				t.Errorf("the cause is missing or holds the text of the proxy: %v", cause)
			}
		})
	}
}

// TestAClosedHandshakeNamesTheServer checks a transport with its own TLS dial,
// which net/http does not trace. No proxy is in use.
func TestAClosedHandshakeNamesTheServer(t *testing.T) {
	t.Parallel()

	tr := &http.Transport{
		DialTLSContext: func(context.Context, string, string) (net.Conn, error) { return nil, io.EOF },
	}

	resp, err := callerror.NewClient(tr, time.Minute).
		Do(t.Context(), http.MethodGet, "https://dustpan.example.com", nil, http.NoBody)
	if err == nil {
		t.Fatal(resp.Body.Close())
	}

	if want := "the server closed the connection with no answer"; err.Error() != want {
		t.Errorf("Do = %v, want %q", err, want)
	}
}

// TestAReusedConnectionNamesTheServer checks the second call on a connection that
// is open through a proxy. It has no TLS handshake, and the server closes the
// connection after it read the request.
//
// Guard under test: GotConn in connectPhase. Without it, the text names the proxy.
func TestAReusedConnectionNamesTheServer(t *testing.T) {
	t.Parallel()

	secure := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(secure.Close)

	ln, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	served := make(chan error, 1)

	go func() { served <- answerOnce(ln, secure.TLS) }()

	roots := x509.NewCertPool()
	roots.AddCert(secure.Certificate())

	client := callerror.NewClient(&http.Transport{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", Host: ln.Addr().String()}),
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13},
	}, time.Minute)

	// net/http sends a POST one time only.
	resp, err := client.Do(t.Context(), http.MethodPost, "https://example.com", nil, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	_, err = io.Copy(io.Discard, resp.Body)
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		t.Fatal(err)
	}

	resp, err = client.Do(t.Context(), http.MethodPost, "https://example.com", nil, http.NoBody)
	if err == nil {
		t.Fatal(resp.Body.Close())
	}

	if want := "the server closed the connection with no answer"; err.Error() != want {
		t.Errorf("Do = %v, want %q", err, want)
	}

	if err = <-served; err != nil {
		t.Error(err)
	}
}

// dialed is a transport whose dial fails in the TLS handshake with handshake, and
// whose call ends with err.
type dialed struct{ handshake, err error }

func (d dialed) RoundTrip(req *http.Request) (*http.Response, error) {
	var state tls.ConnectionState

	httptrace.ContextClientTrace(req.Context()).TLSHandshakeDone(state, d.handshake)

	return nil, d.err
}

// TestHandshakeIsTheFailureOfTheCall checks that Handshake gives the error of a
// handshake only when it ended the call. A dial that the call did not use can fail
// too, for example after the call took the connection of another one.
func TestHandshakeIsTheFailureOfTheCall(t *testing.T) {
	t.Parallel()

	failed := valueError{"tls: protocol version not supported"}

	for name, tc := range map[string]struct {
		transport dialed
		want      error
	}{
		"the handshake ended the call": {dialed{failed, fmt.Errorf("dial: %w", failed)}, failed},
		"a dial that the call left":    {dialed{failed, io.ErrUnexpectedEOF}, nil},
		"a correct handshake":          {dialed{nil, io.ErrUnexpectedEOF}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			resp, err := callerror.NewClient(tc.transport, time.Minute).
				Do(t.Context(), http.MethodGet, "https://dustpan.example.com", nil, http.NoBody)
			if err == nil {
				t.Fatal(resp.Body.Close())
			}

			if got := callerror.Handshake(err); !errors.Is(got, tc.want) || (got == nil) != (tc.want == nil) {
				t.Errorf("Handshake = %v, want %v", got, tc.want)
			}

			if !errors.Is(err, tc.transport.err) || strings.Contains(err.Error(), failed.Error()) {
				t.Errorf("Do = %v, want its cause and no text of the handshake", err)
			}
		})
	}

	if got := callerror.Handshake(nil); got != nil {
		t.Errorf("Handshake(nil) = %v, want nil", got)
	}
}

// answerOnce is a proxy and the server behind it. It takes one connection of ln,
// answers the CONNECT and the first request, reads the second request and closes
// the connection.
func answerOnce(ln net.Listener, config *tls.Config) error {
	conn, err := ln.Accept()
	if err != nil {
		return fmt.Errorf("accept: %w", errors.Join(err, ln.Close()))
	}

	if err = ln.Close(); err != nil {
		return errors.Join(err, conn.Close())
	}

	if _, err = http.ReadRequest(bufio.NewReader(conn)); err != nil {
		return errors.Join(err, conn.Close())
	}

	if _, err = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
		return errors.Join(err, conn.Close())
	}

	server := tls.Server(conn, config)
	requests := bufio.NewReader(server)

	_, err = http.ReadRequest(requests)
	if err == nil {
		_, err = io.WriteString(server, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	}

	if err == nil {
		_, err = http.ReadRequest(requests)
	}

	return errors.Join(err, conn.Close())
}

// closingPeer starts a server that reads a request, writes greets and closes the
// connection. It returns its address.
func closingPeer(t *testing.T, greets string) string {
	t.Helper()

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	served := make(chan struct{})

	t.Cleanup(func() {
		if closeErr := ln.Close(); closeErr != nil {
			t.Errorf("close the listener: %v", closeErr)
		}

		<-served
	})

	go func() {
		defer close(served)

		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}

			greetOnce(conn, greets)
		}
	}()

	return ln.Addr().String()
}

// greetOnce reads a request of conn and what follows an answer to it, so that the
// close sends no reset.
func greetOnce(conn net.Conn, greets string) {
	defer func() {
		if err := conn.Close(); err != nil {
			return
		}
	}()

	in := bufio.NewReader(conn)
	if _, err := http.ReadRequest(in); err != nil {
		return
	}

	if _, err := io.WriteString(conn, greets); err != nil || !strings.HasSuffix(greets, "\r\n\r\n") {
		return
	}

	// The TLS hello of the client.
	if _, err := in.Read(make([]byte, 1<<14)); err != nil {
		return
	}
}

// TestATargetThatIsNoURL checks a target that net/http quotes before it sends.
func TestATargetThatIsNoURL(t *testing.T) {
	t.Parallel()

	secret := rand.Text()

	resp, err := callerror.NewClient(oneAnswer{http.NoBody}, time.Minute).
		Do(t.Context(), http.MethodGet, "https://[/?token="+secret, nil, http.NoBody)
	if err == nil {
		t.Fatal(resp.Body.Close())
	}

	if !errors.Is(err, callerror.ErrNotSent) || callerrortest.Holds(err.Error(), secret) {
		t.Errorf("Do = %v, want ErrNotSent and no part of the URL", err)
	}
}

// quoting is an error with a secret in its text.
type quoting struct {
	secret string
	kind   error
}

func (e *quoting) Error() string { return "malformed answer " + e.secret }

func (e *quoting) Unwrap() error { return e.kind }

// timeoutError is a net.Error for the end of a time limit.
type timeoutError struct{ quoting }

func (*timeoutError) Timeout() bool   { return true }
func (*timeoutError) Temporary() bool { return true }

// TestSafeTexts gives an error of each class with a secret in each field that the
// class can hold, below a url.Error with the secret in its URL.
func TestSafeTexts(t *testing.T) {
	t.Parallel()

	secret := rand.Text()
	quoted := func(kind error) error { return &quoting{secret, kind} }
	addr := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 443, Zone: ""}
	op := func(name string, inner error) error {
		return &net.OpError{Op: name, Net: secret, Source: nil, Addr: addr, Err: inner}
	}

	var leaf x509.Certificate

	leaf.DNSNames = []string{secret}

	for name, tc := range map[string]struct {
		cause error
		want  string
	}{
		"unknown":   {quoted(nil), callerror.Unknown},
		"redirect":  {quoted(callerror.ErrRedirect), "the server answered a redirect"},
		"too large": {quoted(callerror.ErrTooLarge), "the answer is larger than the limit"},
		"not sent":  {quoted(callerror.ErrNotSent), "the request is not valid, so the client did not send it"},
		"too large with a limit": {
			quoted(callerror.TooLarge(1024)), "the answer is larger than the limit of 1024 bytes",
		},
		"proxy refused": {quoted(callerror.ErrProxyRefused), "the proxy refused the connection"},
		"not sent with a path": {
			quoted(callerror.NotSent("/a\n?token=" + secret)),
			`the request is not valid, so the client did not send it: the path "/a\n"`,
		},
		"system roots": {
			&tls.CertificateVerificationError{
				UnverifiedCertificates: nil, Err: x509.SystemRootsError{Err: quoted(nil)},
			},
			"this machine cannot load its root certificates, so it cannot check the certificate of the server",
		},
		"canceled":   {quoted(context.Canceled), "the call was canceled"},
		"deadline":   {quoted(context.DeadlineExceeded), "the call timed out"},
		"timeout":    {&timeoutError{quoting{secret, nil}}, "the call timed out"},
		"cut off":    {quoted(io.ErrUnexpectedEOF), "the answer is cut off"},
		"no answer":  {quoted(io.EOF), "the server closed the connection with no answer"},
		"TLS record": {tls.RecordHeaderError{Msg: secret, RecordHeader: [5]byte{}, Conn: nil}, "the server did not answer with TLS"},
		"TLS version": {
			tlspolicy.WrapHandshake(
				fmt.Errorf("tls: protocol version not supported: %w", quoted(nil)), "server.example:443", "--setting",
			),
			"TLS handshake with server.example:443: TLS 1.2 is not allowed for this destination: " +
				"set --setting server.example:443",
		},
		"certificate name": {
			x509.HostnameError{Certificate: &leaf, Host: secret}, "the certificate of the server is for another name",
		},
		"certificate authority": {
			x509.UnknownAuthorityError{Cert: &leaf}, "the certificate of the server is from an unknown authority",
		},
		"certificate time": {
			x509.CertificateInvalidError{Cert: &leaf, Reason: x509.Expired, Detail: secret},
			"the certificate of the server is expired or not yet valid",
		},
		"certificate": {
			&tls.CertificateVerificationError{UnverifiedCertificates: nil, Err: quoted(nil)},
			"the certificate of the server is not valid",
		},
		"refused": {
			op("dial", os.NewSyscallError(secret, syscall.ECONNREFUSED)),
			"the connection to the server or the proxy failed (192.0.2.1:443): connection refused",
		},
		"no name": {
			op("dial", &net.DNSError{
				UnwrapErr: nil, Err: secret, Name: secret, Server: secret, IsTimeout: false, IsTemporary: false,
				IsNotFound: true,
			}), "the connection to the server or the proxy failed (192.0.2.1:443): the name has no address",
		},
		"name lookup": {
			op("dial", &net.DNSError{
				UnwrapErr: nil, Err: secret, Name: secret, Server: secret, IsTimeout: false, IsTemporary: false,
				IsNotFound: false,
			}), "the connection to the server or the proxy failed (192.0.2.1:443): the name lookup failed",
		},
		"proxy": {op("proxyconnect", quoted(nil)), "the connection to the proxy failed (192.0.2.1:443)"},
		"alert": {op("remote error", quoted(nil)), "the server ended the TLS connection with an alert"},
		"read timeout": {
			op("read", &timeoutError{quoting{secret, nil}}), "the connection failed (192.0.2.1:443): timed out",
		},
		"unknown operation": {op(secret, quoted(nil)), "the connection failed (192.0.2.1:443)"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			target := fakecred.URL("https", "user", secret, "example.com", "") + "/?token=" + secret
			whole := &url.Error{Op: "Get", URL: target, Err: tc.cause}

			got := callerror.Safe(whole)
			if got == nil || got.Error() != tc.want {
				t.Fatalf("Safe = %v, want %q", got, tc.want)
			}

			if again := callerror.Safe(fmt.Errorf("%s: %w", secret, got)); again.Error() != tc.want {
				t.Errorf("Safe of a wrapped safe error = %v, want %q", again, tc.want)
			}

			if found, ok := errors.AsType[*url.Error](got); !ok || found != whole {
				t.Error("the cause is not available")
			}
		})
	}

	if err := callerror.Safe(nil); err != nil {
		t.Errorf("Safe(nil) = %v, want nil", err)
	}
}

// valueError is a cause that is a struct and no pointer: a verb that writes the
// fields of the error around it would write its fields too.
type valueError struct{ Secret string }

func (e valueError) Error() string { return e.Secret }

// TestNoWriterReachesTheCause writes a safe error in each way in which a caller
// can write it, alone and below other errors.
func TestNoWriterReachesTheCause(t *testing.T) {
	t.Parallel()

	secret := rand.Text()
	safe := callerror.Safe(valueError{secret})

	var out bytes.Buffer

	for name, err := range map[string]error{
		"alone": safe, "wrapped": fmt.Errorf("ask for the token: %w", safe),
		"joined": errors.Join(io.ErrClosedPipe, safe), "two": fmt.Errorf("%w: %w", io.ErrClosedPipe, safe),
	} {
		for _, verb := range []string{"%v", "%+v", "%s", "%q", "%x", "%d"} {
			fmt.Fprintf(&out, "%s "+verb+"\n", name, err)
		}

		for _, h := range []slog.Handler{slog.NewTextHandler(&out, nil), slog.NewJSONHandler(&out, nil)} {
			l := slog.New(h)
			l.Info("x", slog.Any("error", err), slog.Group("g", slog.Any("error", err)))
			l.Info("x", slog.Any("errors", []error{err}), slog.Any("in_a_struct", struct{ Err error }{err}))
		}

		log.New(&out, "", 0).Println(err, []error{err})
	}

	fmt.Fprintf(&out, "%#v %#v %d\n", safe, struct{ Err error }{safe}, struct{ Err error }{safe})

	if raw, err := json.Marshal(safe); err != nil {
		t.Error(err)
	} else {
		out.Write(raw)
	}

	if got := out.String(); callerrortest.Holds(got, secret) || !strings.Contains(got, callerror.Unknown) {
		t.Errorf("a writer reaches the cause: %s", got)
	}

	if !errors.Is(safe, valueError{secret}) {
		t.Error("the cause is not available")
	}
}
