package runnerproxysvc_test

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// TestServerTunnelIsBuiltIn checks the built-in tunnel rule to the server:
// the proxy opens a tunnel to the server host of the assignment, and to no
// other host that the rules of the job do not name.
//
// Guard under test: renderRules adds exactly one rule, for the server host
// and port. When the rule names any other host, the control case fails; when
// the proxy allows each host, the case "another host" fails.
func TestServerTunnelIsBuiltIn(t *testing.T) {
	t.Parallel()

	tg := newTarget(t, "")
	a := assignment(inspectRule(testHost, 443))
	a.ServerHost = serverName + ":" + strconv.Itoa(tg.port)
	res := answering([]string{"127.0.0.1"}, serverName, "other.example", testHost)
	r := startLoopback(t, a, res)

	c, _, status := r.connect(t, serverName+":"+strconv.Itoa(tg.port))
	closeQuiet(c)

	if status != http.StatusOK || !tg.waitConn(t) {
		t.Fatalf("server tunnel: status %d, connections %d; want 200 and 1", status, tg.conns.Load())
	}

	for _, target := range []string{
		"other.example:" + strconv.Itoa(tg.port),
		serverName + ":443",
		serverName + ":" + strconv.Itoa(tg.port+1),
		"sub." + serverName + ":" + strconv.Itoa(tg.port),
	} {
		_, _, got := r.connect(t, target)
		if got != http.StatusForbidden {
			t.Errorf("CONNECT %s: status %d, want 403", target, got)
		}
	}

	if got := tg.conns.Load(); got != 1 {
		t.Errorf("connections %d, want 1: the proxy dialed a host that no rule names", got)
	}

	r.log.waitLine(t, blockedPrefix+"CONNECT other.example: no-rule-host")
}

// badAssignments are assignments that the job proxy must refuse at New.
func badAssignments() map[string]func(a *protocol.ProxyAssignment) {
	add := func(r protocol.ProxyRule) func(a *protocol.ProxyAssignment) {
		return func(a *protocol.ProxyAssignment) { a.Rules = append(a.Rules, r) }
	}
	set := func(f func(a *protocol.ProxyAssignment)) func(a *protocol.ProxyAssignment) { return f }
	server := func(h string) func(a *protocol.ProxyAssignment) {
		return set(func(a *protocol.ProxyAssignment) { a.ServerHost = h })
	}
	ranges := func(r string) func(a *protocol.ProxyAssignment) {
		return set(func(a *protocol.ProxyAssignment) { a.AllowedRanges = []string{r} })
	}
	upstream := func(u string) func(a *protocol.ProxyAssignment) {
		return set(func(a *protocol.ProxyAssignment) { a.UpstreamURL = u })
	}

	sameID := tunnelRule("other.example", 443)
	sameID.ID = "server-tunnel"
	badScope := tunnelRule("other.example", 443)
	badScope.Scope = "global"
	badMode := tunnelRule("other.example", 443)
	badMode.Mode = "direct"

	return map[string]func(a *protocol.ProxyAssignment){
		"inspect rule on the server host":  add(inspectRule(serverName, 9443)),
		"rule with the ID of the built-in": add(sameID),
		"unknown scope":                    add(badScope),
		"unknown mode":                     add(badMode),
		"rule that is an address":          add(tunnelRule("93.184.216.34", 443)),
		"unknown operation":                set(func(a *protocol.ProxyAssignment) { a.Operation = "deploy" }),
		"no operation":                     set(func(a *protocol.ProxyAssignment) { a.Operation = "" }),
		"server host is an address":        server("127.0.0.1"),
		"server host is empty":             server(""),
		"server host with a line break":    server("d.example\r\nX"),
		"range too wide":                   ranges("0.0.0.0/0"),
		"range is loopback":                ranges("127.0.0.0/8"),
		"upstream with user information":   upstream("http://user:pw@proxy.example"),
		"upstream with TLS":                upstream("https://proxy.example:3128"),
		"upstream with a path":             upstream("http://proxy.example:3128/x"),
		"upstream with a bad port":         upstream("http://proxy.example:99999"),
		"upstream with capital letters":    upstream("http://Proxy.example:3128"),
	}
}

// TestJobRulesCannotWidenServerTunnel checks that no rule of the job changes
// the built-in tunnel rule, and that an assignment that the proxy cannot apply
// fails at New, so the claim fails before a step starts.
func TestJobRulesCannotWidenServerTunnel(t *testing.T) {
	t.Parallel()

	for name, change := range badAssignments() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			a := assignment(inspectRule(testHost, 443))
			change(&a)
			wantRefused(t, &a)
		})
	}
}

// wantRefused checks that New refuses a, with an error that wraps
// ErrAssignment and holds no value of the assignment.
func wantRefused(t *testing.T, a *protocol.ProxyAssignment) {
	t.Helper()

	srv, err := runnerproxysvc.New(&runnerproxysvc.Config{
		TLS:        tlspolicy.Policy{},
		Assignment: *a, Upstream: nil, Records: &fakeSender{}, Log: newLogBuf(), Resolver: nil,
	})
	if err == nil {
		closeQuiet(srv)
		t.Fatal("New built a job proxy")
	}

	if !errors.Is(err, runnerproxysvc.ErrAssignment) {
		t.Errorf("error %v does not wrap ErrAssignment", err)
	}

	for _, bad := range []string{"user:pw", "\r", "\n"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("the error text holds %q: %q", bad, err.Error())
		}
	}
}

// TestUpstreamCredentialNeedsUpstream checks that a credential for an
// upstream proxy that the pool does not name is refused, and that the error
// holds no credential.
func TestUpstreamCredentialNeedsUpstream(t *testing.T) {
	t.Parallel()

	cred := &protocol.UpstreamCredentialResponse{Username: "pool", Password: probeText}
	cfg := &runnerproxysvc.Config{
		TLS: tlspolicy.Policy{},
		Assignment: assignment(
			inspectRule(testHost, 443),
		),
		Upstream: cred,
		Records:  &fakeSender{},
		Log:      newLogBuf(),
		Resolver: nil,
	}

	_, err := runnerproxysvc.New(cfg)
	if !errors.Is(err, runnerproxysvc.ErrAssignment) {
		t.Fatalf("New = %v, want ErrAssignment", err)
	}

	if strings.Contains(err.Error(), probeText) {
		t.Error("the error text holds the credential")
	}
}

// TestPoolUpstreamGuardComesFirst checks the pool upstream proxy in the dial
// path: the guard checks the resolved rule host before the connection to the
// upstream proxy and the job proxy asks the upstream proxy for the checked
// address.
//
// Guard under test: the check of the rule host before the upstream dial in
// pkg/launcher/proxy/dial.go. When it is removed, the case "denied host" opens
// a connection to the upstream proxy and the check "upstream connections"
// fails.
func TestPoolUpstreamGuardComesFirst(t *testing.T) {
	t.Parallel()

	cred := &protocol.UpstreamCredentialResponse{Username: "pool", Password: probeText}

	// Each case has its own upstream proxy, so that its count is its own.
	upstreamFor := func(t *testing.T) (*target, protocol.ProxyAssignment) {
		t.Helper()

		up := newTarget(t, "HTTP/1.1 200 Connection Established\r\n\r\n")
		a := assignment(tunnelRule(testHost, 443))
		a.UpstreamURL = "http://127.0.0.1:" + strconv.Itoa(up.port)

		return up, a
	}

	t.Run("allowed host goes through the upstream proxy", func(t *testing.T) {
		t.Parallel()

		up, a := upstreamFor(t)
		res := answering([]string{"127.0.0.1"}, testHost)
		r := startLoopbackWith(
			t,
			&runnerproxysvc.Config{
				TLS:        tlspolicy.Policy{},
				Assignment: a,
				Upstream:   cred,
				Records:    &fakeSender{},
				Log:        nil,
				Resolver:   res,
			},
		)

		c, _, status := r.connect(t, testHost+":443")
		closeQuiet(c)

		if status != http.StatusOK {
			t.Fatalf("status %d, want 200", status)
		}

		if got := up.seenLine(); got != "127.0.0.1:443" {
			t.Errorf("the upstream proxy got %q, want the checked address", got)
		}
	})

	t.Run("denied host", func(t *testing.T) {
		t.Parallel()

		up, a := upstreamFor(t)
		before := up.conns.Load()
		res := answering([]string{"127.0.0.1", "10.0.0.1"}, testHost)
		r := startLoopbackWith(
			t,
			&runnerproxysvc.Config{
				TLS:        tlspolicy.Policy{},
				Assignment: a,
				Upstream:   cred,
				Records:    &fakeSender{},
				Log:        nil,
				Resolver:   res,
			},
		)

		_, _, status := r.connect(t, testHost+":443")
		if status != http.StatusForbidden {
			t.Fatalf("status %d, want 403", status)
		}

		text := r.log.waitLine(t, blockedPrefix+"CONNECT "+testHost+": guard-refused")
		if strings.Contains(text, probeText) || strings.Contains(text, "pool") {
			t.Errorf("the job log holds the credential: %q", text)
		}

		if got := up.conns.Load(); got != before {
			t.Errorf("upstream connections went from %d to %d, want no change", before, got)
		}
	})
}

// TestNewNeedsARecordSender checks that no job proxy starts with no way to send
// its records.
func TestNewNeedsARecordSender(t *testing.T) {
	t.Parallel()

	srv, err := runnerproxysvc.New(&runnerproxysvc.Config{
		TLS: tlspolicy.Policy{}, Assignment: assignment(inspectRule(testHost, 443)), Upstream: nil, Records: nil,
		Log: newLogBuf(), Resolver: nil,
	})
	if srv != nil || !errors.Is(err, runnerproxysvc.ErrNoRecords) {
		t.Errorf("New = %v, %v; want %v", srv, err, runnerproxysvc.ErrNoRecords)
	}
}
