package proxy_test

import (
	"bufio"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/callerror/callerrortest"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
)

// rawHost is a TLS host that answers each request with fixed bytes.
type rawHost struct {
	port  int
	roots *x509.CertPool
}

// newRawHost starts a rawHost with a certificate for name.
func newRawHost(t *testing.T, name, answer string) rawHost {
	t.Helper()

	cert, roots := certFor(t, name)
	// The protocol list has no h2, so the job proxy speaks HTTP/1.1.
	ln := tls.NewListener(listenLoopback(t), &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, NextProtos: []string{"http/1.1"},
	})
	served := make(chan struct{})

	t.Cleanup(func() {
		closeNow(t, ln)
		<-served
	})

	go func() {
		defer close(served)

		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			answerOnce(conn, answer)
		}
	}()

	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("the listener has the address %v", ln.Addr())
	}

	return rawHost{port: addr.Port, roots: roots}
}

// answerOnce reads one request of conn, writes answer and closes conn. A failure
// means that the job proxy closed the connection first.
func answerOnce(conn net.Conn, answer string) {
	defer func() {
		if err := conn.Close(); err != nil {
			return
		}
	}()

	if _, err := http.ReadRequest(bufio.NewReader(conn)); err != nil {
		return
	}

	if _, err := io.WriteString(conn, answer); err != nil {
		return
	}
}

// TestAHostileHostReachesNoRecord sends a request to hosts whose answer or
// certificate holds a secret that the job proxy does not know. The record and the
// refusal of the job proxy hold no part of it. An answer that the job proxy can
// read passes to the step, so the test reads no such answer.
func TestAHostileHostReachesNoRecord(t *testing.T) {
	t.Parallel()

	for _, c := range callerrortest.Cases() {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()

			secret := rand.Text()
			answer, name := c.Answer(secret), testHost

			if answer == "" {
				name = secret + ".example.com"
			}

			host := newRawHost(t, name, answer)
			e := newEnv(t,
				withRules(func(int) string { return defaultRules(host.port) }),
				withConfig(func(cfg proxy.Config) proxy.Config {
					cfg.SystemRoots = host.roots

					return cfg
				}))

			target := "https://" + net.JoinHostPort(testHost, strconv.Itoa(host.port)) + "/v1/item"

			// A body that breaks ends the transfer with an error of the step.
			got, err := tryGet(t, e.client(t, http1), target, "")
			if err != nil {
				t.Logf("the step gets the error %v", err)
			}

			checkRefusal(t, c, got, e.sink.lastReq(t, 1), secret)

			if text := fmt.Sprintf("%+v", e.sink.all()); callerrortest.Holds(text, secret) {
				t.Errorf("a record holds a part of the secret: %s", text)
			}
		})
	}
}

// checkRefusal checks the answer that the step gets. A body that breaks and a
// redirect pass to the step.
func checkRefusal(t *testing.T, c callerrortest.Case, got reply, rec proxy.Record, secret string) {
	t.Helper()

	if got.status != http.StatusBadGateway {
		if c.Quoted && !c.Redirects {
			t.Errorf("status %d, want 502 for an answer that is not valid", got.status)
		}

		return
	}

	if rec.Reason == proxy.ReasonNone {
		t.Errorf("record %+v, want a reason for the refusal", rec)
	}

	if text := fmt.Sprintf("%v %s", got.header, got.body); callerrortest.Holds(text, secret) {
		t.Errorf("the refusal holds a part of the secret: %s", text)
	}
}

// failedConnect returns the error of the connect through the upstream proxy at
// port. The dial above it replaces that error, so a test of the dial does not see
// it.
func failedConnect(t *testing.T, port int) error {
	t.Helper()

	target := netip.MustParseAddrPort("127.0.0.1:443")

	conn, err := proxy.ProbeUpstreamConnect(
		t.Context(), loopbackOpen(), answering("127.0.0.1"), upstreamAt(port), target,
	)
	if err == nil {
		closeNow(t, conn)
		t.Fatal("the connect worked")
	}

	return err
}

// TestAHostileUpstreamProxyReachesNoRecord does the same with the answer of an
// upstream proxy to the CONNECT.
func TestAHostileUpstreamProxyReachesNoRecord(t *testing.T) {
	t.Parallel()

	for _, c := range callerrortest.Cases() {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()

			secret := rand.Text()

			answer := c.Answer(secret)
			if answer == "" {
				answer = "HTTP/1.1 407 " + secret + "\r\nProxy-Authenticate: " + secret + "\r\n\r\n" + secret
			}

			f := newFakeUpstream(t, answer)
			dial := proxy.ProbeUpstreamDial(loopbackOpen(), answering("127.0.0.1"), time.Second, upstreamAt(f.port))

			conn, err := dial(t.Context(), testHost, 443)
			if err == nil {
				closeNow(t, conn)
				t.Fatal("the dial worked")
			}

			connectErr := failedConnect(t, f.port)

			// A cut-off answer keeps the job proxy waiting until this limit.
			limits := noLimits()
			limits.DialTimeout = time.Second

			e := newEnv(t, withRules(tunnelRules), withUpstreamProxy(upstreamAt(f.port)), withLimits(limits))

			_, _, status := e.connectRaw(t, testHost+":"+portOf(e))
			if status != http.StatusBadGateway {
				t.Errorf("status %d, want 502", status)
			}

			text := fmt.Sprintf("%v %v %+v", err, connectErr, e.sink.waitFor(t, 1))
			if callerrortest.Holds(text, secret) {
				t.Errorf("an error or a record holds a part of the secret: %s", text)
			}
		})
	}
}
