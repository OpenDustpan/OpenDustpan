package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// The parts of the fake credential of a proxy.
const (
	proxyUser   = "proxy-user"
	proxySecret = "not-a-real-word"
)

// proxyURLOf returns the URL of the proxy at host with the fake credential.
func proxyURLOf(t *testing.T, host string) *url.URL {
	t.Helper()

	u, err := url.Parse(fakecred.URL("http", proxyUser, proxySecret, host, ""))
	if err != nil {
		t.Fatalf("parse the proxy URL: %v", errors.Unwrap(err))
	}

	return u
}

// proxyBasic returns the base64 form of the fake credential.
func proxyBasic() string {
	return base64.StdEncoding.EncodeToString([]byte(proxyUser + ":" + proxySecret))
}

// checkNoSecret fails when out holds the fake credential, plain or in base64.
func checkNoSecret(t *testing.T, what, out string) {
	t.Helper()

	for _, secret := range []string{proxySecret, proxyBasic()} {
		if strings.Contains(out, secret) {
			t.Errorf("%s holds the credential: %s", what, out)
		}
	}
}

// checkQuiet fails when a format verb or a log of err, or of an error that
// err unwraps to, holds the fake credential.
func checkQuiet(t *testing.T, err error) {
	t.Helper()

	if err == nil {
		return
	}

	var b strings.Builder

	slog.New(slog.NewTextHandler(&b, nil)).Error("x", slog.Any("error", err))
	slog.New(slog.NewJSONHandler(&b, nil)).Error("x", slog.Any("error", err))
	fmt.Fprintf(&b, "%v\n%+v\n%#v\n%q\n", err, err, err, err)
	checkNoSecret(t, fmt.Sprintf("the output of %T", err), b.String())
	checkQuiet(t, errors.Unwrap(err))

	if many, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range many.Unwrap() {
			checkQuiet(t, e)
		}
	}
}

// serveRaw accepts connections on ln until the test ends, and calls serve for
// each one with the request that it read.
func serveRaw(t *testing.T, ln net.Listener, serve func(net.Conn, *http.Request)) {
	t.Helper()

	done := make(chan struct{})

	go func() {
		defer close(done)

		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}

			if r, err := http.ReadRequest(bufio.NewReader(c)); err == nil {
				serve(c, r)
			}

			if err := c.Close(); err != nil {
				continue
			}
		}
	}()

	t.Cleanup(func() {
		if err := ln.Close(); err != nil {
			t.Errorf("close the listener: %v", err)
		}

		<-done
	})
}

// listen returns a listener on a free port of the loopback address.
func listen(t *testing.T) net.Listener {
	t.Helper()

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	return ln
}

// echoProxy starts a proxy that refuses each CONNECT with status and sends
// the Proxy-Authorization header back in the status text and in a header. It
// returns the URL of the proxy with the fake credential.
func echoProxy(t *testing.T, status, text string) *url.URL {
	t.Helper()

	ln := listen(t)
	serveRaw(t, ln, func(c net.Conn, r *http.Request) {
		got := r.Header.Get("Proxy-Authorization")
		if got != "Basic "+proxyBasic() {
			t.Error("the proxy did not get the fake credential")
		}

		if _, err := fmt.Fprintf(c, "HTTP/1.1 %s %s %s\r\nX-Echo: %s\r\n\r\n", status, text, got, got); err != nil {
			t.Errorf("answer the CONNECT: %v", err)
		}
	})

	return proxyURLOf(t, ln.Addr().String())
}

// proxiedTransport returns a transport to a server that only proxy reaches,
// and its net/http transport.
func proxiedTransport(t *testing.T, proxy *url.URL) (*httpTransport, *http.Transport) {
	t.Helper()

	tr, err := newTransport("https://server.example", tlspolicy.Policy{})
	if err != nil {
		t.Fatal(err)
	}

	inner, ok := tr.client.Transport.(*http.Transport)
	if !ok {
		t.Fatal("expected HTTP transport")
	}

	inner.Proxy = http.ProxyURL(proxy)
	t.Cleanup(inner.CloseIdleConnections)

	return tr, inner
}

// renewCall sends one call through tr and returns its error.
func renewCall(t *testing.T, tr *httpTransport) error {
	t.Helper()

	_, err := tr.Do(t.Context(), &session.Request{
		Method: http.MethodPost, Path: "/runner/v1/session/renew", Header: nil, Body: nil,
	})
	if err == nil {
		t.Fatal("Do = nil error, want a failure")
	}

	return err
}

// TestProxyStatusText checks a real proxy that sends the credential back in
// its status text: the error keeps the number only. The text of the proxy
// cannot make the launcher advise TLS 1.2.
func TestProxyStatusText(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ status, text, want string }{
		{"407", "you sent", "send the request: the proxy answered with the status 407: check the user"},
		{"502", "you sent", "send the request: the proxy answered with the status 502"},
		{"201", "you sent", "send the request: the proxy answered with the status 201"},
		{"502", "tls: protocol version not supported", "send the request: the proxy answered with the status 502"},
	} {
		tr, _ := proxiedTransport(t, echoProxy(t, tc.status, tc.text))
		err := renewCall(t, tr)
		checkQuiet(t, err)

		if !strings.HasPrefix(err.Error(), tc.want) || !errors.Is(err, errProxyStatus) {
			t.Errorf("status %s: err = %v, want %q", tc.status, err, tc.want)
		}

		if errors.Is(err, tlspolicy.ErrVersionRefused) {
			t.Errorf("status %s: the text of the proxy gave the advice for TLS 1.2", tc.status)
		}
	}
}

// TestDescribeCallAlone checks the second layer on its own: with no hook for
// the status of the proxy, net/http makes an error of the status text, and the
// error of Do does not hold it.
func TestDescribeCallAlone(t *testing.T) {
	t.Parallel()

	tr, inner := proxiedTransport(t, echoProxy(t, "407", "you sent"))
	inner.OnProxyConnectResponse = nil

	err := renewCall(t, tr)
	checkQuiet(t, err)

	if want := "send the request: the HTTP exchange failed"; err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// TestProxyStatusHookAlone checks the first layer on its own: the error of the
// hook holds no text of the proxy.
func TestProxyStatusHookAlone(t *testing.T) {
	t.Parallel()

	res := new(http.Response)
	res.Status = "407 you sent " + proxyBasic()
	res.StatusCode = http.StatusProxyAuthRequired

	err := refuseProxyStatus(t.Context(), nil, nil, res)
	if err == nil {
		t.Fatal("the hook accepted the status 407")
	}

	checkQuiet(t, err)

	res.StatusCode = http.StatusOK
	if err := refuseProxyStatus(t.Context(), nil, nil, res); err != nil {
		t.Errorf("the hook refused the status 200: %v", err)
	}
}

// TestTransportInstallsHook checks that newTransport sets the hook for the
// status of a proxy.
func TestTransportInstallsHook(t *testing.T) {
	t.Parallel()

	_, inner := proxiedTransport(t, nil)

	res := new(http.Response)
	res.StatusCode = http.StatusBadGateway

	if inner.OnProxyConnectResponse == nil ||
		!errors.Is(inner.OnProxyConnectResponse(t.Context(), nil, nil, res), errProxyStatus) {
		t.Error("the transport does not refuse a status of the proxy")
	}
}

// TestProxyURLNotValid checks a proxy URL that does not parse: the error of
// net/url holds the whole URL, and the error of Do does not.
func TestProxyURLNotValid(t *testing.T) {
	t.Parallel()

	_, bad := url.Parse(fakecred.URL("http", proxyUser, proxySecret, "proxy.example:port", ""))
	if bad == nil || !strings.Contains(bad.Error(), proxySecret) {
		t.Fatal("the error of net/url no longer holds the URL: this test proves nothing")
	}

	tr, inner := proxiedTransport(t, nil)
	inner.Proxy = func(*http.Request) (*url.URL, error) { return nil, fmt.Errorf("proxy: %w", bad) }

	err := renewCall(t, tr)
	checkQuiet(t, err)

	if want := "send the request: the HTTP exchange failed"; err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// TestProxyCannotConnect checks a proxy URL with a credential on a closed
// port: the error names the proxy step and the kind, and the caller still finds
// the cause.
func TestProxyCannotConnect(t *testing.T) {
	t.Parallel()

	ln := listen(t)
	addr := ln.Addr().String()

	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}

	tr, _ := proxiedTransport(t, proxyURLOf(t, addr))
	err := renewCall(t, tr)
	checkQuiet(t, err)

	if want := "send the request: connect to the proxy: the connection was refused"; err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}

	var op *net.OpError
	if !errors.Is(err, syscall.ECONNREFUSED) || !errors.As(err, &op) {
		t.Error("errors.Is and errors.As do not reach the cause")
	}

	// The retry of the launcher matches this sentinel.
	client := &session.Client{
		Server: "https://server.example", Transport: tr, Release: "0.0.1", Now: nil, StepUser: nil,
	}

	_, err = client.Send(t.Context(), &session.Request{Method: http.MethodPost, Path: "/x", Header: nil, Body: nil})
	if !errors.Is(err, session.ErrUnavailable) {
		t.Errorf("Send: err = %v, want %v, so that the launcher tries again", err, session.ErrUnavailable)
	}

	checkQuiet(t, err)
}

// rawServer starts a TLS server that answers each request with the bytes of
// answer, and returns a transport to it.
func rawServer(t *testing.T, answer string) *httpTransport {
	t.Helper()

	return rawServerFunc(t, func(c net.Conn, _ *http.Request) {
		if _, err := io.WriteString(c, answer); err != nil {
			t.Errorf("write the answer: %v", err)
		}
	})
}

// rawServerFunc starts a TLS server that gives each connection to serve after
// its first request, and returns a transport to it.
func rawServerFunc(t *testing.T, serve func(net.Conn, *http.Request)) *httpTransport {
	t.Helper()

	certs := httptest.NewUnstartedServer(http.NotFoundHandler())
	certs.StartTLS()
	t.Cleanup(certs.Close)

	ln := tls.NewListener(listen(t), &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: certs.TLS.Certificates,
	})
	serveRaw(t, ln, serve)

	tr, err := newTransport("https://"+ln.Addr().String(), tlspolicy.Policy{})
	if err != nil {
		t.Fatal(err)
	}

	inner, ok := tr.client.Transport.(*http.Transport)
	if !ok {
		t.Fatal("expected HTTP transport")
	}

	inner.TLSClientConfig.RootCAs = x509.NewCertPool()
	inner.TLSClientConfig.RootCAs.AddCert(certs.Certificate())
	t.Cleanup(inner.CloseIdleConnections)

	return tr
}

// TestMalformedAnswer checks a server whose answer is not valid HTTP: no part
// of the answer gets into the error, and a text in it cannot give the advice
// for TLS 1.2.
func TestMalformedAnswer(t *testing.T) {
	t.Parallel()

	const (
		malformed = "the server or the proxy sent a malformed answer"
		hint      = " tls: protocol version not supported "
	)

	secret := proxyBasic() + hint

	for name, tc := range map[string]struct{ answer, want string }{
		"status line": {"nonsense" + secret + "\r\n\r\n", "send the request: " + malformed},
		"status code": {"HTTP/1.1 " + secret + "\r\n\r\n", "send the request: " + malformed},
		"header":      {"HTTP/1.1 200 OK\r\n" + secret + "\r\n\r\n", "send the request: " + malformed},
		"length": {
			"HTTP/1.1 200 OK\r\nContent-Length: " + secret + "\r\n\r\n", "send the request: the HTTP exchange failed",
		},
		"location": {
			"HTTP/1.1 302 Found\r\nLocation: https://%zz" + proxyBasic() + "\r\nContent-Length: 0\r\n\r\n",
			"send the request: the HTTP exchange failed",
		},
		"redirect": {
			"HTTP/1.1 302 Found\r\nLocation: https://x.example/" + proxyBasic() + "\r\nContent-Length: 0\r\n\r\n",
			"send the request: the server answered a redirect",
		},
		"trailer": {
			"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nTrailer: X-End\r\n\r\n0\r\n" + secret + "\r\n\r\n",
			"read the answer: " + malformed,
		},
		"short body": {
			"HTTP/1.1 200 OK\r\nContent-Length: 999\r\n\r\n" + secret,
			"read the answer: the connection ended before the end of the answer",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := renewCall(t, rawServer(t, tc.answer))
			checkQuiet(t, err)

			if err.Error() != tc.want {
				t.Errorf("err = %v, want %q", err, tc.want)
			}

			if errors.Is(err, tlspolicy.ErrVersionRefused) {
				t.Error("the text of the answer gave the advice for TLS 1.2")
			}
		})
	}
}

// timeoutError is a network error of a time limit.
type timeoutError struct{ error }

func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

// TestKinds checks the text of each kind of failure. Each cause also holds the
// fake credential in the text around it.
func TestKinds(t *testing.T) {
	t.Parallel()

	noHost, lookup := new(net.DNSError), new(net.DNSError)
	noHost.Err, noHost.IsNotFound = proxyBasic(), true
	lookup.Err, lookup.IsTimeout = proxyBasic(), true

	alertText := errors.New("tls: bad certificate") //nolint:err113 // The text of crypto/tls.
	alert := &net.OpError{Op: "remote error", Net: "", Source: nil, Addr: nil, Err: alertText}
	version := errors.New("tls: server selected unsupported protocol version 303") //nolint:err113 // As in crypto/tls.
	certificate := &tls.CertificateVerificationError{
		UnverifiedCertificates: nil,
		Err:                    valueError("tls: protocol version not supported"),
	}

	for want, cause := range map[string]error{
		"the call was canceled":                               context.Canceled,
		"the call timed out":                                  timeoutError{io.ErrNoProgress},
		"the DNS lookup found no such host":                   noHost,
		"the DNS lookup failed":                               lookup,
		"the TLS certificate is from an unknown authority":    x509.UnknownAuthorityError{Cert: nil},
		"the TLS certificate is for another host":             x509.HostnameError{Certificate: new(x509.Certificate), Host: "x"},
		"the TLS certificate is expired or not yet valid":     x509.CertificateInvalidError{Cert: nil, Reason: x509.Expired, Detail: ""},
		"the TLS handshake failed: the answer is not TLS":     http.ErrSchemeMismatch,
		"the TLS handshake failed: the other side refused it": alert,
		"the TLS handshake failed":                            valueError("tls: internal error"),
		"the connection was reset":                            syscall.ECONNRESET,
		"the network has no route to the host":                syscall.EHOSTUNREACH,
		"the connection ended before the end of the answer":   io.EOF,
		"the HTTP exchange failed":                            io.ErrNoProgress,
		"TLS handshake with server.example:443: TLS 1.2 is not allowed for this destination: " +
			"set --tls12-destinations server.example:443": version,
	} {
		err := describeCall(fmt.Errorf("%s: %w", proxyBasic(), cause), "server.example:443")
		checkQuiet(t, err)

		if err.Error() != want || !errors.Is(err, cause) {
			t.Errorf("describeCall(%T) = %v, want %q", cause, err, want)
		}
	}

	// The text of a certificate cannot give the advice for TLS 1.2.
	err := describeCall(certificate, "server.example:443")
	if want := "the TLS certificate is not valid"; err.Error() != want || errors.Is(err, tlspolicy.ErrVersionRefused) {
		t.Errorf("describeCall(certificate) = %v, want %q", err, want)
	}

	// A verb that prints the fields of the error does not print the cause.
	checkQuiet(t, newCallError("the kind", valueError(proxyBasic())))

	if err := describeCall(nil, "server.example:443"); err != nil {
		t.Errorf("describeCall(nil) = %v", err)
	}
}

// TestRefusedInputIsNotInTheError checks the errors before a call: the server
// URL, the path and the method never get into the text.
func TestRefusedInputIsNotInTheError(t *testing.T) {
	t.Parallel()

	for _, base := range []string{
		fakecred.URL("https", proxyUser, proxySecret, "server.example", ""),
		fakecred.URL("http", proxyUser, proxySecret, "server.example", ""),
		fakecred.URL("https", proxyUser, proxySecret, "server.example:port", ""),
	} {
		_, err := newTransport(base, tlspolicy.Policy{})
		if !errors.Is(err, errTransport) {
			t.Errorf("newTransport = %v, want %v", err, errTransport)
		}

		checkQuiet(t, err)
	}

	tr, _ := proxiedTransport(t, nil)

	for _, req := range []*session.Request{
		{Method: http.MethodGet, Path: "//" + proxyBasic(), Header: nil, Body: nil},
		{Method: http.MethodGet, Path: "/%zz" + proxyBasic(), Header: nil, Body: nil},
		{Method: "bad method " + proxyBasic(), Path: "/", Header: nil, Body: nil},
	} {
		_, err := tr.Do(t.Context(), req)
		if err == nil {
			t.Error("Do accepted a request that is not valid")
		}

		checkQuiet(t, err)
	}
}

// TestRunLogHoldsNoProxyCredential runs the phase with the logger and the
// transport of the binary, behind a proxy that sends the credential back.
func TestRunLogHoldsNoProxyCredential(t *testing.T) {
	t.Parallel()

	tr, _ := proxiedTransport(t, echoProxy(t, "407", "you sent"))
	workDir := t.TempDir()

	state, err := newStepState(workDir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := state.Close(); err != nil {
			t.Errorf("close the step state: %v", err)
		}
	})

	var out bytes.Buffer

	log := newLogger(&out)
	code := run.Run(t.Context(), &run.Config{
		Client: &session.Client{
			Server: "https://server.example", Transport: tr, Release: "0.0.1", Now: nil, StepUser: nil,
		},
		Handoff: runner.HandoffTokenPrefix + "abc", WorkDir: workDir, Path: "", Logger: log, Stop: nil, Grace: nil,
		RenewEvery: 0, ChunkSize: 0, FlushEvery: 0, Retry: 0, Sleep: nil, StepState: state, Audit: logAudit{log: log},
		StepUser: nil, SecretsDir: t.TempDir(),
		Capabilities: func() (runner.CapabilitySets, error) {
			return runner.CapabilitySets{Permitted: 0, Effective: 0, Ambient: 0, NoNewPrivs: true}, nil
		},
	})

	if code != launcher.ExitHandoff {
		t.Errorf("Run = %d, want %d", code, launcher.ExitHandoff)
	}

	for _, want := range []string{"open the job session", "POST /runner/v1/session", "with the status 407"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the log does not hold %q: %s", want, out.String())
		}
	}

	checkNoSecret(t, "the log", out.String())
}

// loggerChildEnv makes TestStandardLogger run as its own child process.
const loggerChildEnv = "DUSTPAN_TEST_LOGGER_CHILD"

// TestStandardLogger checks the standard logger of the process, which net/http
// uses for bytes of an answer that no call asked for. A child process starts
// the launcher, because the start changes the whole process, and then gets such
// bytes from a real server.
func TestStandardLogger(t *testing.T) {
	t.Parallel()

	if os.Getenv(loggerChildEnv) != "" {
		unsolicitedAnswer(t)

		return
	}

	//nolint:gosec // The program is the test binary itself.
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestStandardLogger$")
	cmd.Env = []string{loggerChildEnv + "=1"}

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run the child: %v\n%s", err, out)
	}

	checkNoSecret(t, "the output of the launcher", string(out))

	if !strings.Contains(string(out), "a library wrote a log message") {
		t.Errorf("the message left no record: %s", out)
	}
}

// unsolicitedAnswer starts the launcher with a command line that it refuses,
// and then lets a server write to an idle connection.
func unsolicitedAnswer(t *testing.T) {
	t.Helper()

	// A test binary with cgo ends at the protection of the process, and one
	// without cgo ends at the command line. Both ends come after the logger.
	if code := launch([]string{launcher.Binary, "no-such-mode"}, os.Stderr); code == launcher.ExitOK {
		t.Fatal("launch accepted a mode that does not exist")
	}

	if _, ok := stdlog.Writer().(libraryLog); !ok {
		t.Error("the launcher did not set the standard logger")
	}

	idle, closed := make(chan struct{}), make(chan struct{})
	tr := rawServerFunc(t, func(c net.Conn, _ *http.Request) {
		defer close(closed)

		if _, err := io.WriteString(c, "HTTP/1.1 204 No Content\r\n\r\n"); err != nil {
			t.Errorf("write the answer: %v", err)
		}

		<-idle

		if _, err := io.WriteString(c, "you sent "+proxyBasic()); err != nil {
			t.Errorf("write to the idle connection: %v", err)
		}

		// net/http writes its message before it closes the connection.
		if _, err := c.Read(make([]byte, 1)); err == nil {
			t.Error("the client sent more bytes")
		}
	})

	_, err := tr.Do(t.Context(), &session.Request{Method: http.MethodGet, Path: "/", Header: nil, Body: nil})
	close(idle)
	<-closed

	if err != nil {
		t.Errorf("Do: %v", err)
	}
}
