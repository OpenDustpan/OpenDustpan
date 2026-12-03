package proxy_test

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
)

// fakeUpstream is a plain HTTP proxy for the tests. It records the CONNECT
// that it gets and answers with a fixed text.
type fakeUpstream struct {
	port  int
	conns atomic.Int32

	mu     sync.Mutex
	target string
	auth   string
}

// newFakeUpstream starts a proxy that answers each CONNECT with reply.
func newFakeUpstream(t *testing.T, reply string) *fakeUpstream {
	t.Helper()

	l := listenLoopback(t)

	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("the listener has no TCP address")
	}

	f := &fakeUpstream{port: addr.Port, conns: atomic.Int32{}, mu: sync.Mutex{}, target: "", auth: ""}

	// accept ends before the cleanup closes the connections, so that no
	// connection opens after the close and keeps serve waiting.
	var accept, wg sync.WaitGroup

	var open sync.Map

	accept.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}

			f.conns.Add(1)
			open.Store(c, struct{}{})

			wg.Go(func() { f.serve(c, reply) })
		}
	})

	t.Cleanup(func() {
		closeNow(t, l)
		accept.Wait()
		open.Range(func(k, _ any) bool {
			if c, ok := k.(net.Conn); ok {
				closeNow(t, c)
			}

			return true
		})
		wg.Wait()
	})

	return f
}

// serve reads one CONNECT from c, records it and answers. The cleanup of the
// test closes c, so a read that never ends stops there.
func (f *fakeUpstream) serve(c net.Conn, reply string) {
	req, err := http.ReadRequest(bufio.NewReader(c))
	if err != nil {
		return
	}

	f.mu.Lock()
	f.target, f.auth = req.RequestURI, req.Header.Get("Proxy-Authorization")
	f.mu.Unlock()

	if _, err := io.WriteString(c, reply); err != nil {
		return
	}

	// Keep the connection open until the test closes it.
	if _, err := io.Copy(io.Discard, c); err != nil {
		return
	}
}

func (f *fakeUpstream) seenTarget() string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.target
}

func (f *fakeUpstream) seenAuth() string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.auth
}

const connectOK = "HTTP/1.1 200 Connection Established\r\n\r\n"

// loopbackOpen is the outbound rules that let the fake upstream proxy on the
// loopback address pass. Public and private addresses stay as they are.
func loopbackOpen() egress.Rules {
	return egress.Rules{Allow: nil, LoopbackForTests: true}
}

func upstreamAt(port int) *proxy.UpstreamProxy {
	return &proxy.UpstreamProxy{Host: "127.0.0.1", Port: port, Username: "pool", Password: probeValue}
}

// TestUpstreamAsksForCheckedAddress checks that the job proxy opens the
// upstream connection to the upstream proxy and asks it for the address that
// the guard checked, with the credential of the pool.
func TestUpstreamAsksForCheckedAddress(t *testing.T) {
	t.Parallel()

	f := newFakeUpstream(t, connectOK)
	dial := proxy.ProbeUpstreamDial(loopbackOpen(), answering("127.0.0.1"), time.Second, upstreamAt(f.port))

	c, err := dial(t.Context(), testHost, 443)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}

	closeNow(t, c)

	if got := f.seenTarget(); got != "127.0.0.1:443" {
		t.Errorf("the upstream proxy got target %q, want the checked address", got)
	}

	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("pool:"+probeValue))
	if f.seenAuth() != want {
		t.Error("the upstream proxy got no credential of the pool")
	}
}

// TestUpstreamConnectChecksTarget is the removal test of the check of the
// target address in guardDialer.upstreamDial. It calls upstreamDial directly,
// so the check of DialContext does not run first. When the check is removed,
// the connect goes to the fake upstream proxy and both checks below fail.
//
// The probe has no job proxy and no record sink, so this test cannot check a
// record. Through a job proxy, the check of DialContext refuses the same
// target first, so no request can reach this check alone. The check returns
// ErrGuardRefused, the same error as that check, and the job proxy writes it
// as the record guard-refused with status 403. TestUpstreamNotDialedForDeniedHost
// checks that record.
func TestUpstreamConnectChecksTarget(t *testing.T) {
	t.Parallel()

	targets := []string{
		"10.0.0.1:443", "169.254.169.254:443", "192.168.1.1:443", "[::ffff:10.0.0.1]:443", "[fe80::1]:443",
	}

	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			t.Parallel()

			f := newFakeUpstream(t, connectOK)

			c, err := proxy.ProbeUpstreamConnect(
				t.Context(), loopbackOpen(), answering("127.0.0.1"),
				upstreamAt(f.port), netip.MustParseAddrPort(target),
			)
			if c != nil {
				closeNow(t, c)
			}

			if !errors.Is(err, proxy.ErrGuardRefused) {
				t.Errorf("connect error %v, want ErrGuardRefused", err)
			}

			if got := f.conns.Load(); got != 0 {
				t.Errorf("the job proxy opened %d connections to the upstream proxy, want 0", got)
			}

			if got := f.seenTarget(); got != "" {
				t.Errorf("the upstream proxy got the target %q", got)
			}
		})
	}
}

// TestUpstreamNotDialedForDeniedHost is the guard of the rule host before the
// upstream connection. Guard under test: the check in guardDialer.resolve and
// the check in guardDialer.upstreamDial. When both are removed, the dial opens
// a connection to the fake upstream proxy and the count check below fails. The
// denial entry of the same refusal is the 403 and the record guard-refused.
func TestUpstreamNotDialedForDeniedHost(t *testing.T) {
	t.Parallel()

	tests := map[string]*resolver{
		"private":     answering("10.0.0.1"),
		"metadata":    answering("169.254.169.254"),
		"mixed":       answering("127.0.0.1", "10.0.0.1"),
		"mapped ipv4": answering("::ffff:10.0.0.1"),
	}

	for name, res := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFakeUpstream(t, connectOK)
			dial := proxy.ProbeUpstreamDial(loopbackOpen(), res, time.Second, upstreamAt(f.port))

			if _, err := dial(t.Context(), testHost, 443); !errors.Is(err, proxy.ErrGuardRefused) {
				t.Errorf("dial error %v, want ErrGuardRefused", err)
			}

			if got := f.conns.Load(); got != 0 {
				t.Errorf("the job proxy opened %d connections to the upstream proxy, want 0", got)
			}

			// The denial entry: a CONNECT through a job proxy with the same
			// upstream proxy gets 403 and writes the record guard-refused.
			e := newEnv(t, withRules(tunnelRules), withResolver(res), withUpstreamProxy(upstreamAt(f.port)))
			checkGuardRefused(t, e)

			if got := f.conns.Load(); got != 0 {
				t.Errorf("the job proxy opened %d connections to the upstream proxy, want 0", got)
			}
		})
	}
}

// checkGuardRefused sends a CONNECT to the test host through e and checks the
// refusal and its record: status 403 and the fixed reason guard-refused.
func checkGuardRefused(t *testing.T, e *env) {
	t.Helper()

	_, _, status := e.connectRaw(t, testHost+":"+portOf(e))
	if status != http.StatusForbidden {
		t.Fatalf("status %d, want 403", status)
	}

	if rec := e.sink.waitFor(t, 1)[0]; rec.Reason != proxy.ReasonGuardRefused || rec.Host != testHost {
		t.Errorf("record %+v, want guard-refused for %s", rec, testHost)
	}
}

// TestUpstreamAddressIsChecked is the guard of the address of the upstream
// proxy, after the job proxy selected it. Guards under test: the resolve call
// for the upstream host in guardDialer.upstreamDial, and the Control check of
// the connect (guardControl). Each one refuses the private address alone: when
// only the resolve call is removed, guardControl refuses at connect time and
// the test still passes. The test fails only when both are removed. No
// address can pass guardControl and fail the resolve check, because both use
// the same rules.
func TestUpstreamAddressIsChecked(t *testing.T) {
	t.Parallel()

	for _, host := range []string{"10.0.0.2", "169.254.169.254", "192.168.1.1"} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()

			up := &proxy.UpstreamProxy{Host: host, Port: 3128, Username: "", Password: ""}
			dial := proxy.ProbeUpstreamDial(strictRules(), answering("93.184.216.34"), time.Second, up)

			if _, err := dial(t.Context(), testHost, 443); !errors.Is(err, proxy.ErrGuardRefused) {
				t.Errorf("dial error %v, want ErrGuardRefused", err)
			}

			// The denial entry of the same refusal through a job proxy.
			e := newEnv(t, withRules(tunnelRules), withResolver(answering("93.184.216.34")),
				withEgress(strictRules()), withUpstreamProxy(up))
			checkGuardRefused(t, e)
		})
	}
}

// TestUpstreamBadAnswerFailsClosed checks that an upstream proxy that refuses,
// or that sends a byte after its answer, ends in a failed dial and not in a
// direct connection. The denial entry of the same failure through a job proxy
// is the 502 and the record dial-failed.
func TestUpstreamBadAnswerFailsClosed(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"refused":      "HTTP/1.1 403 Forbidden\r\n\r\n",
		"bad gateway":  "HTTP/1.1 502 Bad Gateway\r\n\r\n",
		"no answer":    "garbage\r\n\r\n",
		"early bytes":  connectOK + "early",
		"redirect":     "HTTP/1.1 301 Moved\r\nLocation: http://127.0.0.1/\r\n\r\n",
		"proxy wanted": "HTTP/1.1 407 Proxy Authentication Required\r\n\r\n",
	}

	for name, reply := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFakeUpstream(t, reply)
			dial := proxy.ProbeUpstreamDial(loopbackOpen(), answering("127.0.0.1"), time.Second, upstreamAt(f.port))

			if c, err := dial(t.Context(), testHost, 443); !errors.Is(err, proxy.ErrDialFailed) {
				if err == nil {
					closeNow(t, c)
				}

				t.Errorf("dial error %v, want ErrDialFailed", err)
			}

			// The denial entry: a CONNECT through a job proxy with the same
			// upstream proxy gets 502 and writes the record dial-failed.
			e := newEnv(t, withRules(tunnelRules), withUpstreamProxy(upstreamAt(f.port)))

			_, _, status := e.connectRaw(t, testHost+":"+portOf(e))
			if status != http.StatusBadGateway {
				t.Fatalf("status %d, want 502", status)
			}

			if rec := e.sink.waitFor(t, 1)[0]; rec.Reason != proxy.ReasonDialFailed || rec.Host != testHost {
				t.Errorf("record %+v, want dial-failed for %s", rec, testHost)
			}
		})
	}
}

// TestUpstreamErrorHoldsNoCredential checks that the text of a failed dial
// holds neither the credential nor an address.
func TestUpstreamErrorHoldsNoCredential(t *testing.T) {
	t.Parallel()

	f := newFakeUpstream(t, "HTTP/1.1 403 Forbidden\r\n\r\n")
	dial := proxy.ProbeUpstreamDial(loopbackOpen(), answering("127.0.0.1"), time.Second, upstreamAt(f.port))

	_, err := dial(t.Context(), testHost, 443)
	if err == nil {
		t.Fatal("the dial worked")
	}

	for _, bad := range []string{probeValue, "127.0.0.1", "pool"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("the error text holds %q", bad)
		}
	}

	up := upstreamAt(f.port)

	got := fmt.Sprintf("%v %+v %s", up, up, up)
	if strings.Contains(got, probeValue) {
		t.Errorf("a format verb prints the credential: %s", got)
	}
}

// TestUpstreamConfigIsChecked checks that New refuses an upstream proxy that
// cannot be dialed.
func TestUpstreamConfigIsChecked(t *testing.T) {
	t.Parallel()

	tests := map[string]proxy.UpstreamProxy{
		"no host":       {Host: "", Port: 3128, Username: "", Password: ""},
		"no port":       {Host: "proxy.example", Port: 0, Username: "", Password: ""},
		"big port":      {Host: "proxy.example", Port: 70000, Username: "", Password: ""},
		"bad host":      {Host: "proxy.example\r\nX: y", Port: 3128, Username: "", Password: ""},
		"upper host":    {Host: "Proxy.example", Port: 3128, Username: "", Password: ""},
		"colon in name": {Host: "proxy.example", Port: 3128, Username: "a:b", Password: ""},
	}

	for name, up := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if p, err := proxy.NewWithUpstream(baseConfig(newSink()), up); !errors.Is(err, proxy.ErrConfig) {
				if err == nil {
					closeNow(t, p)
				}

				t.Errorf("New error %v, want ErrConfig", err)
			}
		})
	}
}
