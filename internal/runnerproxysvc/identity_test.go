package runnerproxysvc_test

import (
	"bufio"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// identityStart starts a job proxy with one inspect rule for testHost. The
// resolver answers a denied address, and it counts the calls: a request that
// the job proxy refuses before the dial never calls it.
func identityStart(t *testing.T) (*running, *resolver) {
	t.Helper()

	res := answering([]string{"10.0.0.1"}, testHost, "other.example")

	return start(t, assignment(inspectRule(testHost, 443)), res), res
}

// wantNoResolve fails the test when the job proxy asked the resolver for a
// name: no upstream dial may start for a refused request.
func wantNoResolve(t *testing.T, res *resolver) {
	t.Helper()

	if got := res.calls.Load(); got != 0 {
		t.Errorf("resolver calls %d, want 0", got)
	}
}

// connectRefused sends a CONNECT for target, and checks the status and the
// blocked line.
func connectRefused(t *testing.T, target string, status int, line string) {
	t.Helper()

	r, res := identityStart(t)

	if _, _, got := r.connect(t, target); got != status {
		t.Fatalf("target %q: status %d, want %d", target, got, status)
	}

	r.log.waitLine(t, blockedPrefix+line)
	wantNoResolve(t, res)
}

// requestRefused ends TLS with the server name sni, sends the bytes of one
// request, and checks the status and the blocked line.
func requestRefused(t *testing.T, sni, request string, status int, line string) string {
	t.Helper()

	r, res := identityStart(t)

	tc, err := r.tlsToProxy(t, sni)
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}

	if got := rawGet(t, tc, request); got != status {
		t.Errorf("request %q: status %d, want %d", request, got, status)
	}

	text := r.log.waitLine(t, blockedPrefix+line)
	wantNoResolve(t, res)

	return text
}

// TestRequestIdentityChecks checks that an unnamed host, an SNI or a Host
// header that differs from the CONNECT host, and a path that is not canonical
// each get a refusal and a blocked line, with no resolve and no upstream dial.
//
// Guards under test: the rule lookup by CONNECT host, the SNI binding, the
// Host binding and the path check of pkg/launcher/proxy, as this package
// builds the job proxy. The control case below passes the same checks and
// reaches the resolver. When one of the guards is removed, its hostile case
// reaches the resolver too, and the check "resolver calls" fails.
func TestRequestIdentityChecks(t *testing.T) {
	t.Parallel()

	tests := map[string]func(t *testing.T){
		"control passes the checks and reaches the guard": func(t *testing.T) {
			t.Helper()

			r, res := identityStart(t)

			tc, err := r.tlsToProxy(t, testHost)
			if err != nil {
				t.Fatalf("handshake: %v", err)
			}

			if got := rawGet(t, tc, "GET /v1/x HTTP/1.1\r\nHost: "+testHost+"\r\n\r\n"); got != http.StatusForbidden {
				t.Errorf("status %d, want 403 from the outbound guard", got)
			}

			r.log.waitLine(t, blockedPrefix+"GET "+testHost+"/v1/x: guard-refused")

			if got := res.calls.Load(); got != 1 {
				t.Errorf("resolver calls %d, want 1", got)
			}
		},
		"unnamed host": func(t *testing.T) {
			t.Helper()
			connectRefused(t, "other.example:443", http.StatusForbidden, "CONNECT other.example: no-rule-host")
		},
		"named host on another port": func(t *testing.T) {
			t.Helper()
			connectRefused(t, testHost+":8443", http.StatusForbidden, "CONNECT "+testHost+": no-rule-host")
		},
		"address as target": func(t *testing.T) {
			t.Helper()
			connectRefused(t, "127.0.0.1:443", http.StatusBadRequest, "CONNECT -: bad-target")
		},
		"single label as target": func(t *testing.T) {
			t.Helper()
			connectRefused(t, "localhost:443", http.StatusBadRequest, "CONNECT -: bad-target")
		},
		"upper case target": func(t *testing.T) {
			t.Helper()
			connectRefused(t, "API.EXAMPLE.COM:443", http.StatusBadRequest, "CONNECT -: bad-target")
		},
		"target with no port": func(t *testing.T) {
			t.Helper()
			connectRefused(t, testHost, http.StatusBadRequest, "CONNECT -: bad-target")
		},
		"target with a leading zero port": func(t *testing.T) {
			t.Helper()
			connectRefused(t, testHost+":0443", http.StatusBadRequest, "CONNECT -: bad-target")
		},
		"SNI differs from the CONNECT host": func(t *testing.T) {
			t.Helper()

			r, res := identityStart(t)

			if _, err := r.tlsToProxy(t, "other.example"); err == nil {
				t.Fatal("the handshake worked with another server name")
			}

			r.log.waitLine(t, blockedPrefix+"TLS "+testHost+": host-mismatch")
			wantNoResolve(t, res)
		},
		"Host header differs from the CONNECT host": func(t *testing.T) {
			t.Helper()
			requestRefused(t, testHost, "GET /v1/x HTTP/1.1\r\nHost: other.example\r\n\r\n",
				http.StatusMisdirectedRequest, "GET "+testHost+": host-mismatch")
		},
	}

	for name, run := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t)
		})
	}
}

// claimB starts the job proxy of claim B: its own credential, a tunnel rule to
// a local target and a resolver that counts. The job proxy of claim A has the
// credential testCredential.
func claimB(t *testing.T) (*running, *target, *resolver) {
	t.Helper()

	const credentialB = "session-of-claim-b"

	tg := newTarget(t, "")
	res := answering([]string{"127.0.0.1"}, testHost)
	cfg := &runnerproxysvc.Config{
		TLS: tlspolicy.Policy{},
		Assignment: assignment(
			tunnelRule(testHost, tg.port),
		),
		Upstream: nil,
		Records:  &fakeSender{},
		Log:      nil,
		Resolver: res,
	}

	runnerproxysvc.WithLoopbackForTests(cfg)

	return startAs(t, cfg, credentialB), tg, res
}

// TestProxyRefusesCredentialOfAnotherClaim checks that the job proxy of claim
// B refuses the session credential of claim A, opens no upstream connection,
// and writes the blocked line with the fixed reason session-refused.
//
// Guard under test: the session check of sessionConn (Serve). When the
// comparison in sessionConn.check is removed, the credential of claim A passes,
// the proxy resolves the host and connects to the target, and the checks of the
// status, of the connections and of the resolver calls fail. The control case
// shows that the credential of claim B passes the same path.
func TestProxyRefusesCredentialOfAnotherClaim(t *testing.T) {
	t.Parallel()

	const own = "session-of-claim-b"

	encoded := func(userAndPassword string) string {
		return "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(userAndPassword)) + "\r\n"
	}

	tests := map[string]string{
		"credential of claim A": basicOf(testCredential),
		"no credential":         "",
		"empty password":        encoded("claim:"),
		"other user name":       encoded("other:" + own),
		"not base64":            "Proxy-Authorization: Basic %%%\r\n",
		"other scheme":          "Proxy-Authorization: Bearer " + own + "\r\n",
		"two headers":           basicOf(own) + basicOf(testCredential),
		"claim A first":         basicOf(testCredential) + basicOf(own),
		"header Authorization":  strings.Replace(basicOf(own), "Proxy-Authorization", "Authorization", 1),
	}

	for name, auth := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkSessionRefused(t, auth)
		})
	}
}

// checkSessionRefused sends a CONNECT with the header lines auth to the job
// proxy of claim B, and checks the refusal, the blocked line and the absence
// of an upstream connection and of a resolve.
func checkSessionRefused(t *testing.T, auth string) {
	t.Helper()

	b, tg, res := claimB(t)

	_, _, status := b.connectWith(t, testHost+":"+strconv.Itoa(tg.port), auth)
	if status != http.StatusProxyAuthRequired {
		t.Fatalf("status %d, want 407", status)
	}

	text := b.log.waitLine(t, blockedPrefix+"CONNECT "+testHost+": session-refused")

	if tg.waitConn(t) {
		t.Error("the job proxy of claim B opened an upstream connection")
	}

	wantNoResolve(t, res)

	// The denial entry holds the fixed reason and no credential.
	for _, bad := range []string{testCredential, "session-of-claim-b", "Basic", "Proxy-Authorization"} {
		if strings.Contains(text, bad) {
			t.Errorf("the job log holds %q: %q", bad, text)
		}
	}
}

// TestProxyAcceptsCredentialOfOwnClaim is the control of the test above: the
// credential of claim B passes the same path and reaches the target.
func TestProxyAcceptsCredentialOfOwnClaim(t *testing.T) {
	t.Parallel()

	b, tg, _ := claimB(t)

	c, _, status := b.connectWith(t, testHost+":"+strconv.Itoa(tg.port), basicOf("session-of-claim-b"))
	closeQuiet(c)

	if status != http.StatusOK || !tg.waitConn(t) {
		t.Errorf("status %d, connections %d; want 200 and 1", status, tg.conns.Load())
	}
}

// TestSessionCheckRefusesHostileHead sends hostile bytes straight to the
// listener, as if the layers above did not exist: a head with no end, a head
// that is too long, and a line that is not a request. Each gets a blocked line
// with the fixed reason, or a closed connection, and never service.
//
// Guard under test: the limit of the request head and the parse in
// sessionConn.check. When the check is removed, the line "GET / HTTP/1.1" with
// no credential reaches the core and gets a status other than 407.
func TestSessionCheckRefusesHostileHead(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"plain request, no credential": "GET http://" + testHost + "/v1/x HTTP/1.1\r\nHost: " + testHost + "\r\n\r\n",
		"head too long":                "GET / HTTP/1.1\r\nX: " + strings.Repeat("a", 20<<10) + "\r\n\r\n",
		"not a request":                "\x00\x01\x02 junk\r\n\r\n",
		"line break in the target":     "CONNECT a\nb:443 HTTP/1.1\r\nHost: a\r\n\r\n",
	}

	for name, raw := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkHostileHead(t, raw)
		})
	}
}

// checkHostileHead sends raw bytes to the job proxy of claim B and checks that
// it gets a 407 or a closed connection, and no upstream connection.
func checkHostileHead(t *testing.T, raw string) {
	t.Helper()

	b, tg, res := claimB(t)
	c := dial(t, b.addr)

	if _, err := io.WriteString(c, raw); err != nil {
		t.Logf("write: %v", err)
	}

	if resp, err := http.ReadResponse(bufio.NewReader(c), nil); err == nil {
		if cerr := resp.Body.Close(); cerr != nil {
			t.Logf("close: %v", cerr)
		}

		if resp.StatusCode != http.StatusProxyAuthRequired {
			t.Errorf("status %d, want 407 or a closed connection", resp.StatusCode)
		}
	}

	if tg.waitConn(t) {
		t.Error("the job proxy opened an upstream connection")
	}

	wantNoResolve(t, res)

	for line := range strings.SplitSeq(strings.TrimSpace(b.log.text()), "\n") {
		if line != "" && !strings.HasPrefix(line, blockedPrefix) {
			t.Errorf("the job log holds a line that is not a blocked line: %q", line)
		}
	}
}

// TestServeNeedsCredential is the fail-closed test of Serve: no credential
// means no service.
func TestServeNeedsCredential(t *testing.T) {
	t.Parallel()

	srv, err := runnerproxysvc.New(&runnerproxysvc.Config{
		TLS: tlspolicy.Policy{},
		Assignment: assignment(
			inspectRule(testHost, 443),
		),
		Upstream: nil,
		Records:  &fakeSender{},
		Log:      newLogBuf(),
		Resolver: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	var lc net.ListenConfig

	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	defer closeQuiet(l)

	if err := srv.Serve(l, ""); !errors.Is(err, runnerproxysvc.ErrNoCredential) {
		t.Errorf("Serve with no credential = %v, want ErrNoCredential", err)
	}

	if err := srv.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// TestNonCanonicalPathIsRefused checks that a path that is not canonical is
// refused with no change to it, and that the job log never holds it.
//
// Guard under test: the path check before the rule match (jobproxy.CanonicalPath
// in pkg/launcher/proxy). When it is removed, the dot segments reach the
// resolver and the check "resolver calls" fails.
func TestNonCanonicalPathIsRefused(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"/v1/../etc/passwd", "/v1/./x", "/v1//x", "/v1/%2e%2e/x", "/v1/%2E%2e/x", "/v1/x%2fy",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()

			text := requestRefused(t, testHost, "GET "+path+" HTTP/1.1\r\nHost: "+testHost+"\r\n\r\n",
				http.StatusBadRequest, "GET "+testHost+": path-not-canonical")

			if strings.Contains(text, "..") || strings.Contains(text, "%") {
				t.Errorf("the job log holds the raw path: %q", text)
			}
		})
	}
}
