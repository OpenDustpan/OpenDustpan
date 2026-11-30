package runnerproxysvc_test

import (
	"net/http"
	"strings"
	"testing"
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
