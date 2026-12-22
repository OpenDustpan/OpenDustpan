package runnerproxysvc_test

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// lateDenied is an answer with five allowed addresses and a denied one last:
// the dial tries the first few addresses only, but the guard checks them all.
func lateDenied() []string {
	return []string{"127.0.0.1", "127.0.0.1", "127.0.0.1", "127.0.0.1", "127.0.0.1", "10.0.0.1"}
}

// TestBoundDialChecksEachAddress checks that the tunnel dial connects only to
// an address that the outbound guard checked, and that one denied address in
// the answer refuses the whole host.
//
// Guard under test: the check of each address before the connect (resolve in
// pkg/launcher/proxy/dial.go). When it keeps only the allowed addresses of a
// mixed answer, the mixed cases connect to 127.0.0.1, "connections" is 1, and
// the check below fails. The control case shows that the same tunnel opens
// when each address passes.
func TestBoundDialChecksEachAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		answer  []string
		allowed bool
	}{
		{"control: one allowed address", []string{"127.0.0.1"}, true},
		{"mixed: allowed then private", []string{"127.0.0.1", "10.0.0.1"}, false},
		{"mixed: private then allowed", []string{"10.0.0.1", "127.0.0.1"}, false},
		{"mixed: allowed then metadata", []string{"127.0.0.1", "169.254.169.254"}, false},
		{"mixed: late denied address", lateDenied(), false},
		{"mixed: mapped private address", []string{"127.0.0.1", "::ffff:10.0.0.1"}, false},
		{"private only", []string{"10.0.0.1"}, false},
		{"metadata only", []string{"169.254.169.254"}, false},
		{"unspecified", []string{"0.0.0.0"}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tg := newTarget(t, "")
			res := answering(tt.answer, testHost)
			r := startLoopback(t, assignment(tunnelRule(testHost, tg.port)), res)

			c, _, status := r.connect(t, testHost+":"+strconv.Itoa(tg.port))
			closeQuiet(c)

			if tt.allowed {
				if status != http.StatusOK || !tg.waitConn(t) {
					t.Fatalf("status %d, connections %d; want 200 and one connection", status, tg.conns.Load())
				}

				return
			}

			if status != http.StatusForbidden {
				t.Errorf("status %d, want 403", status)
			}

			if got := tg.conns.Load(); got != 0 {
				t.Errorf("connections %d, want 0: the proxy dialed an address of a refused host", got)
			}
		})
	}
}

// TestDenialEntryOfBoundDial is the denial-entry test of the dial guard: a
// refused tunnel writes the blocked line with the fixed reason, and the line
// holds no address and no text of the resolver.
func TestDenialEntryOfBoundDial(t *testing.T) {
	t.Parallel()

	tg := newTarget(t, "")
	res := answering([]string{"127.0.0.1", "10.9.8.7"}, testHost)
	r := startLoopback(t, assignment(tunnelRule(testHost, tg.port)), res)

	_, _, status := r.connect(t, testHost+":"+strconv.Itoa(tg.port))
	if status != http.StatusForbidden {
		t.Fatalf("status %d, want 403", status)
	}

	text := r.log.waitLine(t, blockedPrefix+"CONNECT "+testHost+": guard-refused")
	for _, bad := range []string{"10.9.8.7", "127.0.0.1", strconv.Itoa(tg.port)} {
		if strings.Contains(text, bad) {
			t.Errorf("the blocked line holds %q: %q", bad, text)
		}
	}
}

// changingResolver gives one answer, then another.
type changingResolver struct {
	first, then netip.Addr
	calls       atomic.Int32
}

func (c *changingResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	if c.calls.Add(1) == 1 {
		return []netip.Addr{c.first}, nil
	}

	return []netip.Addr{c.then}, nil
}

// TestBoundDialUsesCheckedAddress checks that a DNS answer that changes after
// the check cannot change the target: the tunnel connects to the checked
// address once and resolves once.
//
// Guard under test: the dial uses the IP address that the check passed. When
// the dial resolves the name again, it gets 10.0.0.1 and does not connect to
// the checked address: the check "connections" fails.
func TestBoundDialUsesCheckedAddress(t *testing.T) {
	t.Parallel()

	tg := newTarget(t, "")
	res := &changingResolver{
		first: netip.MustParseAddr("127.0.0.1"), then: netip.MustParseAddr("10.0.0.1"), calls: atomic.Int32{},
	}
	a := assignment(tunnelRule(testHost, tg.port))
	r := startLoopbackWith(
		t,
		&runnerproxysvc.Config{
			TLS:        tlspolicy.Policy{},
			Assignment: a,
			Upstream:   nil,
			Records:    &fakeSender{},
			Log:        nil,
			Resolver:   res,
		},
	)

	c, _, status := r.connect(t, testHost+":"+strconv.Itoa(tg.port))
	closeQuiet(c)

	if status != http.StatusOK || !tg.waitConn(t) || res.calls.Load() != 1 {
		t.Errorf("status %d, connections %d, resolves %d; want 200, 1 and 1",
			status, tg.conns.Load(), res.calls.Load())
	}
}

// TestPoolRangesOpenPrivateAddressesOnly checks the guard that the pool ranges
// build: a private address opens only inside a pool range, and never an
// address that no range opens.
func TestPoolRangesOpenPrivateAddressesOnly(t *testing.T) {
	t.Parallel()

	g, err := runnerproxysvc.NewGuard([]string{"10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}

	for addr, wantOpen := range map[string]bool{
		"10.1.2.3": true, "::ffff:10.1.2.3": true, "93.184.216.34": true,
		"192.168.1.1": false, "172.16.0.1": false, "127.0.0.1": false, "169.254.169.254": false,
		"100.64.0.1": false, "0.0.0.0": false, "::1": false, "fd00:ec2::254": false,
	} {
		got := g.CheckAddr(netip.MustParseAddr(addr))
		if (got == nil) != wantOpen {
			t.Errorf("CheckAddr(%s) = %v, want open %v", addr, got, wantOpen)
		}

		if got != nil && !errors.Is(got, egress.ErrRefused) {
			t.Errorf("CheckAddr(%s) = %v, want egress.ErrRefused", addr, got)
		}
	}

	var zero runnerproxysvc.Guard
	if zero.CheckAddr(netip.MustParseAddr("93.184.216.34")) == nil {
		t.Error("the zero guard allows a public address")
	}

	for _, bad := range []string{"0.0.0.0/0", "::/0", "10.0.0.0/7", "127.0.0.0/8", "169.254.0.0/16", "nonsense", ""} {
		if _, err := runnerproxysvc.NewGuard([]string{bad}); err == nil {
			t.Errorf("NewGuard accepts the range %q", bad)
		}
	}
}

// TestConstructorRefusesNoGuard is the removal test of the constructor
// check: a Server cannot be built without an outbound guard. Guard under test:
// the "!guard.set" check of newProxyServer. When it is removed, the zero Guard
// gives a Server whose core has the zero rules of pkg/egress, and the check
// below fails because no error comes back.
func TestConstructorRefusesNoGuard(t *testing.T) {
	t.Parallel()

	log, err := runnerproxysvc.NewBlockedLog(newLogBuf())
	if err != nil {
		t.Fatal(err)
	}

	var noGuard runnerproxysvc.Guard

	srv, err := runnerproxysvc.NewProxyServerForTest(noGuard, log)
	if !errors.Is(err, runnerproxysvc.ErrNoGuard) || srv != nil {
		t.Fatalf("constructor = %v, %v; want ErrNoGuard", srv, err)
	}

	good, err := runnerproxysvc.NewGuard(nil)
	if err != nil {
		t.Fatal(err)
	}

	srv, err = runnerproxysvc.NewProxyServerForTest(good, nil)
	if !errors.Is(err, runnerproxysvc.ErrNoLog) || srv != nil {
		t.Fatalf("constructor with no log = %v, %v; want ErrNoLog", srv, err)
	}
}
