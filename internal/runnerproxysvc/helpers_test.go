package runnerproxysvc_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

const (
	// testHost is the host of the proxy rules in the tests.
	testHost = "api.example.com"
	// serverName is the host of the server in the tests.
	serverName = "dustpan.example"
	// probeText is a text that no blocked line may hold.
	probeText = "ZQ9-probe-value-ZQ9"
	// ioWait is the longest wait of a test for something to happen.
	ioWait = 5 * time.Second
	// testCredential is the session credential of the job proxy in the tests.
	testCredential = "session-of-claim-a"
	// blockedPrefix starts each blocked line.
	blockedPrefix = "blocked by the job proxy: "
)

// logBuf is the job log of a test.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
	// before runs with each text before the log has it, or is nil.
	before func(text string)
}

func newLogBuf() *logBuf { return &logBuf{mu: sync.Mutex{}, b: bytes.Buffer{}, before: nil} }

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	before := l.before
	l.mu.Unlock()

	if before != nil {
		before(string(p))
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	n, err := l.b.Write(p)
	if err != nil {
		return n, fmt.Errorf("write the test log: %w", err)
	}

	return n, nil
}

// runBefore sets the function that runs with each text before the log has it.
func (l *logBuf) runBefore(f func(text string)) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.before = f
}

func (l *logBuf) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.b.String()
}

// waitLine waits until the log has a line with the text want, and returns the
// whole log.
func (l *logBuf) waitLine(t *testing.T, want string) string {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), ioWait)
	defer cancel()

	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()

	for {
		if slices.Contains(strings.Split(l.text(), "\n"), want) {
			return l.text()
		}

		select {
		case <-ctx.Done():
			t.Fatalf("the job log has no line %q, it holds %q", want, l.text())
		case <-tick.C:
		}
	}
}

// recordOf builds the record of a request that the job proxy did not allow.
func recordOf(method, host, path string, reason proxy.Reason) proxy.Record {
	return proxy.Record{
		ID:        0,
		Part:      proxyrecord.PartRefused,
		Job:       "",
		Phase:     "",
		Unit:      "",
		Operation: "",
		Mode:      "",
		Method:    method,
		Host:      host,
		Path:      path,
		RuleID:    "",
		Allowed:   false,
		Reason:    reason,
		Status:    0,
		Bytes:     0,
		Time:      time.Time{},
	}
}

// resolver is a test resolver with a count of its calls.
type resolver struct {
	answers map[string][]netip.Addr
	calls   atomic.Int32
}

func (r *resolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	r.calls.Add(1)

	return r.answers[host], nil
}

// answering gives the same answer for each name of names.
func answering(addrs []string, names ...string) *resolver {
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, netip.MustParseAddr(a))
	}

	r := &resolver{answers: map[string][]netip.Addr{}, calls: atomic.Int32{}}
	for _, n := range names {
		r.answers[n] = out
	}

	return r
}

// inspectRule is an inspect rule that allows GET under /v1.
func inspectRule(host string, port int) protocol.ProxyRule {
	return protocol.ProxyRule{
		Scope: "unit", ID: "api", Operations: []string{"plan"}, Host: host, Port: port, Mode: "inspect",
		Methods: []string{"GET"}, Paths: []string{"/v1/**"}, Credential: "", ClientCertificate: "",
		ServerTrust: "system",
	}
}

// tunnelRule is a tunnel rule.
func tunnelRule(host string, port int) protocol.ProxyRule {
	return protocol.ProxyRule{
		Scope: "unit", ID: "tun", Operations: []string{"plan"}, Host: host, Port: port, Mode: "tunnel",
		Methods: nil, Paths: nil, Credential: "", ClientCertificate: "", ServerTrust: "system",
	}
}

// assignment builds the assignment of a plan job.
func assignment(rules ...protocol.ProxyRule) protocol.ProxyAssignment {
	return protocol.ProxyAssignment{
		Namespace: "acme", Unit: "acme/payments", Operation: "plan", Rules: rules, RulesDigest: "",
		ServerHost: serverName + ":9443", AllowedRanges: nil, UpstreamURL: "",
	}
}

// running is a job proxy that serves on a loopback listener.
type running struct {
	srv  *runnerproxysvc.Server
	addr string
	log  *logBuf
}

// startLoopbackWith starts the job proxy for cfg, and lets its guard pass the
// loopback addresses, so that a test can use a server on the local host.
func startLoopbackWith(t *testing.T, cfg *runnerproxysvc.Config) *running {
	t.Helper()

	runnerproxysvc.WithLoopbackForTests(cfg)

	return startWith(t, cfg)
}

// startWith starts the job proxy for cfg on a loopback listener.
func startWith(t *testing.T, cfg *runnerproxysvc.Config) *running {
	t.Helper()

	return startAs(t, cfg, testCredential)
}

// startAs is startWith for the claim with the session credential cred.
func startAs(t *testing.T, cfg *runnerproxysvc.Config, cred string) *running {
	t.Helper()

	r := &running{srv: nil, addr: "", log: newLogBuf()}
	cfg.Log = r.log

	srv, err := runnerproxysvc.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var lc net.ListenConfig

	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	r.srv, r.addr = srv, l.Addr().String()
	done := make(chan struct{})

	go func() {
		defer close(done)

		if serr := srv.Serve(l, cred); serr != nil {
			t.Errorf("Serve: %v", serr)
		}
	}()

	t.Cleanup(func() {
		if cerr := srv.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}

		<-done
	})

	return r
}

// start starts the job proxy for the assignment with a resolver.
func start(t *testing.T, a protocol.ProxyAssignment, res *resolver) *running {
	t.Helper()

	return startWith(
		t,
		&runnerproxysvc.Config{
			TLS:        tlspolicy.Policy{},
			Assignment: a,
			Upstream:   nil,
			Records:    newSender(),
			Log:        nil,
			Resolver:   res,
		},
	)
}

// startLoopback is start with a guard that passes the loopback addresses.
func startLoopback(t *testing.T, a protocol.ProxyAssignment, res *resolver) *running {
	t.Helper()

	return startLoopbackWith(
		t,
		&runnerproxysvc.Config{
			TLS:        tlspolicy.Policy{},
			Assignment: a,
			Upstream:   nil,
			Records:    newSender(),
			Log:        nil,
			Resolver:   res,
		},
	)
}

// dial opens a connection with a deadline.
func dial(t *testing.T, addr string) net.Conn {
	t.Helper()

	var d net.Dialer

	d.Timeout = ioWait

	c, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { closeQuiet(c) })

	return c
}

// closeQuiet closes c. A close that fails at the end of a test has no
// recovery.
func closeQuiet(c io.Closer) {
	if err := c.Close(); err != nil {
		return
	}
}

// connect sends a CONNECT for target and returns the connection, a reader and
// the status of the answer.
func (r *running) connect(t *testing.T, target string) (net.Conn, *bufio.Reader, int) {
	t.Helper()

	return r.connectWith(t, target, basicOf(testCredential))
}

// basicOf returns the Proxy-Authorization header line for a session
// credential. An empty text gives no header line.
func basicOf(credential string) string {
	if credential == "" {
		return ""
	}

	value := base64.StdEncoding.EncodeToString([]byte(runnerproxysvc.SessionUser + ":" + credential))

	return "Proxy-Authorization: Basic " + value + "\r\n"
}

// connectWith is connect with the header line auth.
func (r *running) connectWith(t *testing.T, target, auth string) (net.Conn, *bufio.Reader, int) {
	t.Helper()

	c := dial(t, r.addr)

	if _, err := io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n"+auth+"\r\n"); err != nil {
		t.Fatalf("write: %v", err)
	}

	br := bufio.NewReader(c)

	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatalf("CONNECT %q: %v", target, err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Logf("close: %v", err)
	}

	return c, br, resp.StatusCode
}

// bufferedConn reads first from a reader that holds bytes already read.
type bufferedConn struct {
	net.Conn

	br *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return keep(b.br.Read(p)) }

// keep returns its arguments. The errors of a connection keep their identity,
// because crypto/tls compares them with io.EOF.
func keep(n int, err error) (int, error) { return n, err }

// tlsToProxy opens a CONNECT to testHost:443 and ends TLS with the CA of the
// proxy for the server name name.
func (r *running) tlsToProxy(t *testing.T, name string) (*tls.Conn, error) {
	t.Helper()

	c, br, status := r.connect(t, testHost+":443")
	if status != http.StatusOK {
		t.Fatalf("CONNECT status %d", status)
	}

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(r.srv.CACertificatePEM())

	tc := tls.Client(&bufferedConn{Conn: c, br: br}, &tls.Config{
		ServerName: name, RootCAs: pool, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
	})

	err := tc.HandshakeContext(t.Context())
	if err != nil {
		return tc, fmt.Errorf("handshake: %w", err)
	}

	return tc, nil
}

// rawGet sends the bytes of one request on tc and returns the status.
func rawGet(t *testing.T, tc *tls.Conn, req string) int {
	t.Helper()

	if _, err := io.WriteString(tc, req); err != nil {
		t.Fatalf("write: %v", err)
	}

	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Logf("close: %v", err)
	}

	return resp.StatusCode
}

// target is a TCP server on the loopback address. It counts the connections
// that it accepts. With a reply, it answers the CONNECT of an upstream proxy
// and records its target line.
type target struct {
	port  int
	conns atomic.Int32

	mu   sync.Mutex
	line string
}

func newTarget(t *testing.T, reply string) *target {
	t.Helper()

	var lc net.ListenConfig

	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("the listener has no TCP address")
	}

	tg := &target{port: addr.Port, conns: atomic.Int32{}, mu: sync.Mutex{}, line: ""}

	// accept ends before the cleanup closes the connections, so that no
	// connection opens after the close and keeps serve waiting.
	var accept, wg sync.WaitGroup

	var open sync.Map

	accept.Go(func() {
		for {
			c, aerr := l.Accept()
			if aerr != nil {
				return
			}

			tg.conns.Add(1)
			open.Store(c, struct{}{})

			wg.Go(func() { tg.serve(c, reply) })
		}
	})

	t.Cleanup(func() {
		closeQuiet(l)
		accept.Wait()
		open.Range(func(k, _ any) bool {
			if c, ok := k.(net.Conn); ok {
				closeQuiet(c)
			}

			return true
		})
		wg.Wait()
	})

	return tg
}

// serve answers one connection. The cleanup of the test closes c, so a read
// that never ends stops there.
func (tg *target) serve(c net.Conn, reply string) {
	if reply != "" {
		req, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil {
			return
		}

		tg.mu.Lock()
		tg.line = req.RequestURI
		tg.mu.Unlock()

		if _, err := io.WriteString(c, reply); err != nil {
			return
		}
	}

	if _, err := io.Copy(io.Discard, c); err != nil {
		return
	}
}

// waitConn waits until the target has accepted one connection, and reports
// whether it has. The accept loop runs after the dial of the job proxy ends.
func (tg *target) waitConn(t *testing.T) bool {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), ioWait)
	defer cancel()

	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()

	for tg.conns.Load() != 1 {
		select {
		case <-ctx.Done():
			return tg.conns.Load() == 1
		case <-tick.C:
		}
	}

	return true
}

func (tg *target) seenLine() string {
	tg.mu.Lock()
	defer tg.mu.Unlock()

	return tg.line
}
