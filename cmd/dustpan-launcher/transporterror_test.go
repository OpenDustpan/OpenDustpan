package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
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

	serveConns(t, ln, func(c net.Conn) {
		if r, err := http.ReadRequest(bufio.NewReader(c)); err == nil {
			serve(c, r)
		}
	})
}

// serveConns accepts connections on ln until the test ends, and calls serve
// for each one in its own goroutine.
func serveConns(t *testing.T, ln net.Listener, serve func(net.Conn)) {
	t.Helper()

	var wg sync.WaitGroup

	wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}

			wg.Go(func() {
				serve(c)

				if err := c.Close(); err != nil {
					return
				}
			})
		}
	})

	t.Cleanup(func() {
		if err := ln.Close(); err != nil {
			t.Errorf("close the listener: %v", err)
		}

		wg.Wait()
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

// downloadCall downloads into sink through tr, and returns the error of the call.
func downloadCall(t *testing.T, tr *httpTransport, sink io.Writer) error {
	t.Helper()

	_, err := tr.Stream(t.Context(), &session.StreamRequest{
		Request: session.Request{Method: http.MethodGet, Path: "/plan", Header: nil, Body: nil},
		Body:    nil, Size: 0, Sink: sink, SinkMax: 1 << 20,
	})
	if err == nil {
		t.Fatal("Stream = nil error, want a failure")
	}

	return err
}

// fullDisk is a sink that fails.
type fullDisk struct{}

// Write implements io.Writer.
func (fullDisk) Write([]byte) (int, error) { return 0, syscall.ENOSPC }

// TestDownloadNamesAnErrorOfTheSink checks that a failure on this machine keeps
// its text: it is not the failure of the server.
func TestDownloadNamesAnErrorOfTheSink(t *testing.T) {
	t.Parallel()

	err := downloadCall(t, rawServer(t, "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\nplan"), fullDisk{})
	if !errors.Is(err, syscall.ENOSPC) || err.Error() != "read the answer: "+syscall.ENOSPC.Error() {
		t.Errorf("err = %v, want the error of the sink", err)
	}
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
// the status of the proxy, net/http makes an error of the status text alone.
// The error of Do does not hold it, and a status text that is the text of an
// error of crypto/tls does not give the advice for TLS 1.2.
func TestDescribeCallAlone(t *testing.T) {
	t.Parallel()

	for _, text := range []string{
		"you sent %s", "tls: protocol version not supported", "tls: server selected unsupported protocol version 303",
	} {
		ln := listen(t)
		serveRaw(t, ln, func(c net.Conn, r *http.Request) {
			status := strings.ReplaceAll(text, "%s", r.Header.Get("Proxy-Authorization"))
			if _, err := io.WriteString(c, "HTTP/1.1 502 "+status+"\r\n\r\n"); err != nil {
				t.Errorf("answer the CONNECT: %v", err)
			}
		})

		tr, inner := proxiedTransport(t, proxyURLOf(t, ln.Addr().String()))
		inner.OnProxyConnectResponse = nil

		err := renewCall(t, tr)
		checkQuiet(t, err)

		if want := "send the request: connect through the proxy: the HTTP exchange failed"; err.Error() != want {
			t.Errorf("text %q: err = %v, want %q", text, err, want)
		}

		if errors.Is(err, tlspolicy.ErrVersionRefused) {
			t.Errorf("text %q gave the advice for TLS 1.2", text)
		}
	}
}

// TestProxyGivesNoAnswer checks a proxy that takes the CONNECT and gives no
// valid answer: the error names the proxy.
func TestProxyGivesNoAnswer(t *testing.T) {
	t.Parallel()

	for answer, want := range map[string]string{
		"":                 "the connection ended before the end of the answer",
		"nonsense\r\n\r\n": "the other side sent a malformed answer",
	} {
		ln := listen(t)
		serveRaw(t, ln, func(c net.Conn, _ *http.Request) {
			if _, err := io.WriteString(c, answer); err != nil {
				t.Errorf("answer the CONNECT: %v", err)
			}
		})

		tr, _ := proxiedTransport(t, proxyURLOf(t, ln.Addr().String()))
		err := renewCall(t, tr)
		checkQuiet(t, err)

		if want = "send the request: connect through the proxy: " + want; err.Error() != want {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
}

// tunnelProxy starts a proxy that opens a tunnel to a TLS server for its first
// connection and gives the TLS side to first. It gives each later connection to
// later after the CONNECT, with no answer. It returns a transport through it.
func tunnelProxy(t *testing.T, first func(net.Conn, *bufio.Reader), later func()) *httpTransport {
	t.Helper()

	certs := httptest.NewUnstartedServer(http.NotFoundHandler())
	certs.StartTLS()
	t.Cleanup(certs.Close)

	var count atomic.Int32

	ln := listen(t)
	serveRaw(t, ln, func(c net.Conn, _ *http.Request) {
		if count.Add(1) > 1 {
			later()

			return
		}

		if _, err := io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
			t.Errorf("answer the CONNECT: %v", err)
		}

		tc := tls.Server(c, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: certs.TLS.Certificates})
		first(tc, bufio.NewReader(tc))
	})

	tr, inner := proxiedTransport(t, proxyURLOf(t, ln.Addr().String()))
	// The certificate of the test server is for this name.
	inner.TLSClientConfig.ServerName = "example.com"
	inner.TLSClientConfig.RootCAs = x509.NewCertPool()
	inner.TLSClientConfig.RootCAs.AddCert(certs.Certificate())

	return tr
}

// readCall reads one request of a tunnel.
func readCall(t *testing.T, br *bufio.Reader) {
	t.Helper()

	if _, err := http.ReadRequest(br); err != nil {
		t.Errorf("read the request: %v", err)
	}
}

// answerCall answers one request of a tunnel with no body.
func answerCall(t *testing.T, c net.Conn) {
	t.Helper()

	if _, err := io.WriteString(c, "HTTP/1.1 204 No Content\r\n\r\n"); err != nil {
		t.Errorf("answer the request: %v", err)
	}
}

// TestNewTryNamesTheProxy checks a call whose reused connection ends: net/http
// tries again with a new CONNECT, and the proxy gives no answer to it.
func TestNewTryNamesTheProxy(t *testing.T) {
	t.Parallel()

	tr := tunnelProxy(t, func(c net.Conn, br *bufio.Reader) {
		readCall(t, br)
		answerCall(t, c)
		readCall(t, br)
	}, func() {})

	// net/http tries only a call again that it can repeat, so this is a GET.
	req := &session.Request{Method: http.MethodGet, Path: "/", Header: nil, Body: nil}
	if _, err := tr.Do(t.Context(), req); err != nil {
		t.Fatalf("the first call: %v", err)
	}

	_, err := tr.Do(t.Context(), req)

	const want = "send the request: connect through the proxy: the connection ended before the end of the answer"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// TestReusedConnectionDoesNotNameTheProxy checks a call whose CONNECT still
// waits when it gets the connection of another call. The server then ends that
// connection, so the failure is not at the proxy.
func TestReusedConnectionDoesNotNameTheProxy(t *testing.T) {
	t.Parallel()

	started, waiting, end := make(chan struct{}), make(chan struct{}), make(chan struct{})
	tr := tunnelProxy(t, func(c net.Conn, br *bufio.Reader) {
		readCall(t, br)
		close(started)
		<-waiting
		answerCall(t, c)
		readCall(t, br)
	}, func() {
		close(waiting)
		<-end
	})

	first := make(chan error, 1)

	go func() {
		_, err := tr.Do(t.Context(), &session.Request{Method: http.MethodGet, Path: "/", Header: nil, Body: nil})
		first <- err
	}()

	<-started

	err := renewCall(t, tr)
	close(end)

	if firstErr := <-first; firstErr != nil {
		t.Errorf("the first call: %v", firstErr)
	}

	if want := "send the request: the connection ended before the end of the answer"; err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// TestOtherHandshakeGivesNoAdvice checks a call that ends with another error
// than the recorded error of a handshake: the error describes the end.
func TestOtherHandshakeGivesNoAdvice(t *testing.T) {
	t.Parallel()

	_, trace := watch(t.Context())
	trace.handshake = valueError("tls: server selected unsupported protocol version 303")

	err := trace.describe(io.EOF, "server.example:443")
	if want := "the connection ended before the end of the answer"; err.Error() != want ||
		errors.Is(err, tlspolicy.ErrVersionRefused) {
		t.Errorf("err = %v, want %q with no advice", err, want)
	}
}

// TestSOCKSProxy checks the failures of a SOCKS proxy: the error names the
// proxy and holds no credential.
func TestSOCKSProxy(t *testing.T) {
	t.Parallel()

	const refused = "the SOCKS handshake failed"

	for name, tc := range map[string]struct {
		answers []string
		want    string
	}{
		"credential refused": {[]string{"\x05\x02", "\x01\x01"}, refused},
		"no method":          {[]string{"\x05\xff"}, refused},
		"no route":           {[]string{"\x05\x00", "\x05\x04\x00\x01\x00\x00\x00\x00\x00\x00"}, refused},
		"not SOCKS":          {[]string{"HTTP/1.1 400 Bad Request\r\n\r\n"}, refused},
		"hangup":             {nil, "the connection ended before the end of the answer"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ln := listen(t)
			serveConns(t, ln, func(c net.Conn) {
				for _, answer := range tc.answers {
					writeAfterRead(answer)(c)
				}

				// Read the last message, so that the close is not a reset.
				writeAfterRead("")(c)
			})

			proxy := proxyURLOf(t, ln.Addr().String())
			proxy.Scheme = "socks5"

			tr, _ := proxiedTransport(t, proxy)
			err := renewCall(t, tr)
			checkQuiet(t, err)

			if want := "send the request: connect through the SOCKS proxy: " + tc.want; err.Error() != want {
				t.Errorf("err = %v, want %q", err, want)
			}
		})
	}
}

// TestHandshakeThroughProxy checks the TLS handshake with a server behind a
// proxy, which net/http makes itself: a server with TLS 1.2 gives the advice,
// and a server that does not speak TLS gives its own text.
func TestHandshakeThroughProxy(t *testing.T) {
	t.Parallel()

	old := httptest.NewUnstartedServer(http.NotFoundHandler())
	oldVersion := uint16(tls.VersionTLS12)
	old.TLS = &tls.Config{MinVersion: oldVersion, MaxVersion: oldVersion}
	old.StartTLS()
	t.Cleanup(old.Close)

	for name, tc := range map[string]struct {
		serve func(c net.Conn)
		want  string
	}{
		"tls 1.2": {
			func(c net.Conn) { join(t, c, old.Listener.Addr().String()) },
			"TLS handshake with server.example:443: TLS 1.2 is not allowed for this destination: " +
				"set --tls12-destinations server.example:443",
		},
		"plain HTTP": {writeAfterRead("HTTP/1.1 400 Bad Request\r\n\r\n"), "the TLS handshake failed: the answer is not TLS"},
		"other text": {writeAfterRead("220 mail.example ready\r\n"), "the TLS handshake failed: the answer is not TLS"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ln := listen(t)
			serveRaw(t, ln, func(c net.Conn, _ *http.Request) {
				if _, err := io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\n"); err == nil {
					tc.serve(c)
				}
			})

			tr, _ := proxiedTransport(t, proxyURLOf(t, ln.Addr().String()))
			err := renewCall(t, tr)
			checkQuiet(t, err)

			if want := "send the request: " + tc.want; err.Error() != want {
				t.Errorf("err = %v, want %q", err, want)
			}
		})
	}
}

// writeAfterRead returns a function that reads once and then writes text.
func writeAfterRead(text string) func(net.Conn) {
	return func(c net.Conn) {
		if _, err := c.Read(make([]byte, 4096)); err != nil {
			return
		}

		if _, err := io.WriteString(c, text); err != nil {
			return
		}
	}
}

// join copies c to a new connection to addr and back until both ends close.
func join(t *testing.T, c net.Conn, addr string) {
	t.Helper()

	var d net.Dialer

	up, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Errorf("connect to the server: %v", err)

		return
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		copyHalf(up, c, func() {})
	}()

	copyHalf(c, up, func() {})
	<-done

	if err := up.Close(); err != nil {
		t.Errorf("close the connection to the server: %v", err)
	}
}

// TestCertificateTextGivesNoAdvice checks a server whose certificate does not
// parse: crypto/tls puts text of the certificate into an error of its own, and
// that text must not give the advice for TLS 1.2.
func TestCertificateTextGivesNoAdvice(t *testing.T) {
	t.Parallel()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	const uriTag = 6

	uri := new(asn1.RawValue)
	uri.Class, uri.Tag = asn1.ClassContextSpecific, uriTag
	uri.Bytes = []byte("http://a/%zz protocol version not supported " +
		"tls: server selected unsupported protocol version 303")

	names, err := asn1.Marshal([]asn1.RawValue{*uri})
	if err != nil {
		t.Fatal(err)
	}

	template := new(x509.Certificate)
	template.SerialNumber = big.NewInt(1)
	template.ExtraExtensions = []pkix.Extension{
		{Id: asn1.ObjectIdentifier{2, 5, 29, 17}, Critical: false, Value: names},
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}

	pair := new(tls.Certificate)
	pair.Certificate, pair.PrivateKey = [][]byte{der}, key

	ln := tls.NewListener(listen(t), &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{*pair}})
	serveRaw(t, ln, func(net.Conn, *http.Request) { t.Error("the launcher accepted the certificate") })

	tr, err := newTransport("https://"+ln.Addr().String(), tlspolicy.Policy{})
	if err != nil {
		t.Fatal(err)
	}

	err = renewCall(t, tr)
	if want := "send the request: the TLS handshake failed"; err.Error() != want ||
		errors.Is(err, tlspolicy.ErrVersionRefused) {
		t.Errorf("err = %v, want %q with no advice", err, want)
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
		malformed = "the other side sent a malformed answer"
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

			tr := rawServer(t, tc.answer)

			for _, err := range []error{renewCall(t, tr), downloadCall(t, tr, io.Discard)} {
				checkQuiet(t, err)

				if err.Error() != tc.want {
					t.Errorf("err = %v, want %q", err, tc.want)
				}

				if errors.Is(err, tlspolicy.ErrVersionRefused) {
					t.Error("the text of the answer gave the advice for TLS 1.2")
				}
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

	alert := &net.OpError{
		Op: "remote error", Net: "", Source: nil, Addr: nil, Err: valueError("tls: bad certificate"),
	}

	for want, cause := range map[string]error{
		"the call was canceled":                                context.Canceled,
		"the call timed out":                                   timeoutError{io.ErrNoProgress},
		"the DNS lookup found no such host":                    noHost,
		"the DNS lookup failed":                                lookup,
		"the TLS certificate is from an unknown authority":     x509.UnknownAuthorityError{Cert: nil},
		"the TLS certificate is for another host":              x509.HostnameError{Certificate: new(x509.Certificate), Host: "x"},
		"the TLS certificate is expired or not yet valid":      x509.CertificateInvalidError{Cert: nil, Reason: x509.Expired, Detail: ""},
		"the TLS handshake failed: the answer is not TLS":      http.ErrSchemeMismatch,
		"the other side ended the connection with a TLS alert": alert,
		"the connection was reset":                             syscall.ECONNRESET,
		"the connection did not open": &net.OpError{
			Op: "dial", Net: "", Source: nil, Addr: nil, Err: syscall.EADDRNOTAVAIL,
		},
		"the network has no route to the host":              syscall.EHOSTUNREACH,
		"the connection ended before the end of the answer": io.EOF,
		"the HTTP exchange failed":                          io.ErrNoProgress,
	} {
		err := describeCall(fmt.Errorf("%s: %w", proxyBasic(), cause), nil, "server.example:443")
		checkQuiet(t, err)

		if err.Error() != want || !errors.Is(err, cause) {
			t.Errorf("describeCall(%T) = %v, want %q", cause, err, want)
		}
	}

	// A verb that prints the fields of the error does not print the cause.
	checkQuiet(t, newCallError("the kind", valueError(proxyBasic())))

	if err := describeCall(nil, nil, "server.example:443"); err != nil {
		t.Errorf("describeCall(nil) = %v", err)
	}
}

// TestVersionRefusal checks which handshake errors give the advice for TLS 1.2:
// only the whole text of the two errors of crypto/tls for the version.
func TestVersionRefusal(t *testing.T) {
	t.Parallel()

	alert := func(op, text string) error {
		return &net.OpError{Op: op, Net: "", Source: nil, Addr: nil, Err: valueError(text)}
	}

	const local = "tls: server selected unsupported protocol version 303"

	for _, tc := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{valueError(local), true},
		{alert("remote error", versionAlert), true},
		{valueError(versionAlert), false},
		{valueError("x " + local), false},
		{valueError(local + " x"), false},
		{valueError("tls: failed to parse certificate from server: " + versionAlert), false},
		{alert("remote error", "tls: bad certificate"), false},
		{alert("local error", versionAlert), false},
		{&tls.CertificateVerificationError{UnverifiedCertificates: nil, Err: valueError(local)}, false},
	} {
		if got := versionRefusal(tc.err, "server.example:443"); (got != nil) != tc.want ||
			tc.want != errors.Is(got, tlspolicy.ErrVersionRefused) {
			t.Errorf("versionRefusal(%v) = %v, want a refusal: %t", tc.err, got, tc.want)
		}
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
	out := runLog(t, tr, runner.HandoffTokenPrefix+"abc")

	for _, want := range []string{"open the job session", "POST /runner/v1/session", "with the status 407"} {
		if !strings.Contains(out, want) {
			t.Errorf("the log does not hold %q: %s", want, out)
		}
	}

	checkNoSecret(t, "the log", out)
}

// TestRunLogHoldsNoServerText runs the phase against a server that sends the
// session exchange back in its error body, with control characters and with
// more text than a log line can hold.
func TestRunLogHoldsNoServerText(t *testing.T) {
	t.Parallel()

	const word = "not-a-real-token"

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Contains(got, []byte(word)) {
			t.Errorf("the exchange holds no handoff token: %v", err)
		}

		body, err := json.Marshal(protocol.Error{
			Code:      "\x1b[31m" + string(got),
			Message:   "\x1b[2J\r\nlevel=ERROR forged " + string(got) + strings.Repeat("A", 1<<20),
			Supported: string(got),
		})
		if err != nil {
			t.Errorf("encode the answer: %v", err)
		}

		w.WriteHeader(http.StatusBadRequest)

		if _, err := w.Write(body); err != nil {
			t.Errorf("write the answer: %v", err)
		}
	}))
	t.Cleanup(srv.Close)

	tr, err := newTransport(srv.URL, tlspolicy.Policy{})
	if err != nil {
		t.Fatal(err)
	}

	tr.client.Transport = srv.Client().Transport
	out := runLog(t, tr, runner.HandoffTokenPrefix+word)

	if !strings.Contains(out, "the server answered with the status 400 and an unknown code") {
		t.Errorf("the log does not name the status: %.2000s", out)
	}

	for _, bad := range []string{word, "forged", "AAAA", "[31m", "[2J"} {
		if strings.Contains(out, bad) {
			t.Errorf("the log holds %q of the answer: %.2000s", bad, out)
		}
	}
}

// runLog runs the phase through tr with the logger of the binary, and returns
// the log. The session exchange must fail.
func runLog(t *testing.T, tr *httpTransport, handoff string) string {
	t.Helper()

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
		Handoff:    handoff,
		WorkDir:    workDir,
		Path:       "",
		Logger:     log,
		Stop:       nil,
		Grace:      nil,
		RenewEvery: 0,
		ChunkSize:  0,
		FlushEvery: 0,
		Retry:      0,
		Sleep:      nil,
		Clock:      nil,
		StepState:  state,
		Audit:      logAudit{log: log},
		StepUser:   nil,
		SecretsDir: t.TempDir(),
		Capabilities: func() (runner.CapabilitySets, error) {
			return runner.CapabilitySets{Permitted: 0, Effective: 0, Ambient: 0, NoNewPrivs: true}, nil
		},
	})

	if code != launcher.ExitHandoff {
		t.Errorf("Run = %d, want %d", code, launcher.ExitHandoff)
	}

	return out.String()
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

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("find the test binary: %v", err)
	}

	cmd := command(exe, "-test.run=^TestStandardLogger$")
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
