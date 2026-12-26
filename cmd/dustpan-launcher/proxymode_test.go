package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// proxyCredential is the session credential of the claim in the tests of the
// proxy mode.
const proxyCredential = "proxy-mode-test-credential-0123456789abcdef"

// lockedErr is a stderr sink that the serve goroutine of the proxy mode and
// the test share.
type lockedErr struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *lockedErr) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	n, err := w.b.Write(p)
	if err != nil {
		return n, fmt.Errorf("write the stderr of the mode: %w", err)
	}

	return n, nil
}

func (w *lockedErr) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.b.String()
}

// proxyHandoffDoc returns the handoff document of a claim with one tunnel
// rule, as the coordinator writes it to the standard input of the mode.
func proxyHandoffDoc(t *testing.T) string {
	t.Helper()

	doc := proxyHandoff{
		Assignment: protocol.ProxyAssignment{
			Namespace: "acme", Unit: "opentofu:acme:web", Operation: "plan",
			Rules: []protocol.ProxyRule{{
				Scope: "unit", ID: "tun", Operations: []string{"plan"}, Host: "srv.example.test", Port: 443,
				Mode: "tunnel", Methods: nil, Paths: nil, Credential: "", ClientCertificate: "",
				ServerTrust: "system",
			}},
			RulesDigest: "sha256:test", ServerHost: "dustpan.test:9443", AllowedRanges: []string{"10.20.0.0/16"},
			UpstreamURL: "",
		},
		Credential: proxyCredential,
		Upstream:   nil,
		// No test reaches this server: the name does not resolve.
		Session: proxySessionKey{
			Server: "https://dustpan.test:9443",
			ID:     "rps-one",
			Seed:   make([]byte, ed25519.SeedSize),
		},
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("encode the handoff: %v", err)
	}

	return string(raw)
}

// TestProxyMode drives the proxy mode of the launcher: it reads the handoff
// from its standard input, serves the job proxy of the claim as a user of its
// own, refuses a connection with no session credential and a host that no
// rule names, and stops on the stop channel, as it stops on SIGTERM.
func TestProxyMode(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("the job proxy refuses root; run the suite as a user of its own")
	}

	errBuf := &lockedErr{mu: sync.Mutex{}, b: strings.Builder{}}
	log := newLogger(errBuf, run.NewLogMask())

	stop := make(chan struct{})

	code := make(chan launcher.ExitCode, 1)

	go func() {
		code <- proxyModeWith(proxyOptions{listen: "127.0.0.1:0", socket: "", policy: tlspolicy.Policy{}}, strings.NewReader(proxyHandoffDoc(t)), errBuf, log, stop)
	}()

	addr := waitForProxyLine(t, errBuf, "127.0.0.1:")

	// A connection with no session credential of the claim gets 407 and
	// writes the blocked line with the reason session-refused.
	if status := connectStatus(t, addr, "", "srv.example.test:443"); status != http.StatusProxyAuthRequired {
		t.Errorf("CONNECT with no credential = %d, want 407", status)
	}

	// A connection with the credential, for a host that no rule names, gets
	// 403.
	if status := connectStatus(t, addr, proxyCredential, "other.example.test:443"); status != http.StatusForbidden {
		t.Errorf("CONNECT to a host with no rule = %d, want 403", status)
	}

	// A connection with the credential, for the host of the rule, passes the
	// session check and the rule, and fails only at the dial: the host of
	// the test does not resolve.
	if status := connectStatus(t, addr, proxyCredential, "srv.example.test:443"); status != http.StatusBadGateway {
		t.Errorf("CONNECT to the host of the rule = %d, want 502 from the dial", status)
	}

	close(stop)

	stopTimer := time.NewTimer(10 * time.Second)
	defer stopTimer.Stop()

	select {
	case got := <-code:
		if got != launcher.ExitOK {
			t.Errorf("proxyModeWith = %d, want %d", got, launcher.ExitOK)
		}
	case <-stopTimer.C:
		t.Fatal("the proxy mode did not stop")
	}

	// The blocked lines are written by a queue that the close of the server
	// flushes, so the lines are read after the mode ended.
	out := errBuf.String()
	for _, want := range []string{
		"the job proxy of the claim listens",
		"blocked by the job proxy: CONNECT srv.example.test: session-refused",
		"blocked by the job proxy: CONNECT other.example.test: no-rule-host",
		"blocked by the job proxy: CONNECT srv.example.test: resolve-failed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the stderr of the mode = %q, want it to hold %q", out, want)
		}
	}

	if strings.Contains(out, proxyCredential) {
		t.Error("the stderr of the mode holds the session credential")
	}
}

// TestProxyModeRefusesRoot checks the refusal of the user of the process: the
// proxy runs as a user of its own, and a user with every capability is not a
// user of its own.
func TestProxyModeRefusesRoot(t *testing.T) {
	t.Parallel()

	if !proxyUIDRefused(0) {
		t.Error("proxyUIDRefused(0) = false, want the refusal of root")
	}

	if proxyUIDRefused(65534) {
		t.Error("proxyUIDRefused(65534) = true, want none")
	}
}

// TestProxyModeSession checks which proxy session of the handoff document the
// proxy mode refuses.
func TestProxyModeSession(t *testing.T) {
	t.Parallel()

	handoff := proxyHandoffDoc(t)

	for name, edit := range map[string]func(s map[string]any){
		"no session ID":  func(s map[string]any) { s["id"] = "" },
		"no seed":        func(s map[string]any) { s["seed"] = "" },
		"a short seed":   func(s map[string]any) { s["seed"] = "AAAA" },
		"another server": func(s map[string]any) { s["server"] = "https://other.test:9443" },
		"another port":   func(s map[string]any) { s["server"] = "https://dustpan.test:9444" },
		"no TLS":         func(s map[string]any) { s["server"] = "http://dustpan.test:9443" },
		"no server":      func(s map[string]any) { s["server"] = "" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			doc := mutateHandoff(t, handoff, func(m map[string]any) {
				s, ok := m["session"].(map[string]any)
				if !ok {
					t.Fatal("the handoff holds no session")
				}

				edit(s)
			})

			srv, _, code := buildClaimProxy(
				strings.NewReader(doc),
				io.Discard,
				newLogger(io.Discard, run.NewLogMask()),
				tlspolicy.Policy{},
			)
			if srv != nil || code != launcher.ExitHandoff {
				t.Errorf("buildClaimProxy = %v, %d, want no proxy and %d", srv, code, launcher.ExitHandoff)
			}
		})
	}
}

// TestProxyModeUsage checks what the command line of the proxy mode refuses,
// and what the handoff document of the coordinator refuses.
func TestProxyModeUsage(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		argv []string
	}{
		{name: "no listen", argv: []string{launcher.Binary, proxyModeName}},
		{
			name: "unspecified listen",
			argv: []string{launcher.Binary, proxyModeName, proxyListenFlag, "0.0.0.0:3128"},
		},
		{
			name: "a flag of another mode",
			argv: []string{launcher.Binary, proxyModeName, proxyListenFlag, "127.0.0.1:3128", "--server", "https://x"},
		},
		{
			name: "listen without a port",
			argv: []string{launcher.Binary, proxyModeName, proxyListenFlag, "127.0.0.1"},
		},
		{
			name: "listen twice",
			argv: []string{
				launcher.Binary, proxyModeName, proxyListenFlag, "127.0.0.1:1", proxyListenFlag, "127.0.0.1:2",
			},
		},
		{name: "another mode", argv: []string{launcher.Binary, "run"}},
		// Guard under test: the check that the address flag is --listen. A flag
		// of another name with a valid address is not the proxy mode.
		{
			name: "another flag with an address",
			argv: []string{launcher.Binary, proxyModeName, "--other", "127.0.0.1:1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := parseProxyArgv(tc.argv); err == nil {
				t.Errorf("parseProxyArgv(%q) = nil error, want one", tc.argv)
			}
		})
	}

	t.Run("the command line of the proxy mode parses back", func(t *testing.T) {
		t.Parallel()

		listen, err := parseProxyArgv([]string{launcher.Binary, proxyModeName, proxyListenFlag, "10.20.0.1:3128"})
		if err != nil || listen.listen != "10.20.0.1:3128" || listen.policy.Listener() != tls.VersionTLS13 {
			t.Fatalf("parseProxyArgv = %q, %v; want 10.20.0.1:3128", listen.listen, err)
		}
	})

	handoff := proxyHandoffDoc(t)

	docCases := []struct {
		name  string
		input string
	}{
		{name: "not a document", input: "{}"},
		{
			name: "no credential",
			input: strings.Replace(
				handoff, `"credential":"`+proxyCredential+`"`, `"credential":""`, 1,
			),
		},
		{name: "no rule", input: strings.Replace(handoff, `"rules":[{`, `"rules":[x{`, 1)},
		{name: "too long", input: strings.Repeat("x", maxProxyHandoff+10)},
		// Guard under test: the size limit. The document is valid, and the
		// padding after it is white space, so only the limit refuses it.
		{name: "valid but over the size limit", input: handoff + strings.Repeat(" ", maxProxyHandoff)},
		// Guard under test: the strict decode. A field that the document
		// does not define is refused, not dropped.
		{
			name:  "unknown field",
			input: strings.Replace(handoff, `"credential":`, `"extra":"x","credential":`, 1),
		},
		// Guard under test: the strict decode. Two readers of a repeated name can
		// take different values.
		{
			name:  "repeated field",
			input: strings.Replace(handoff, `"credential":`, `"credential":"other","credential":`, 1),
		},
		{name: "data after the document", input: handoff + "{}"},
		// Guard under test: the check that the claim has a rule. A claim
		// with no rule needs no proxy, so the mode refuses to start one.
		{name: "no rules", input: mutateHandoff(t, handoff, func(m map[string]any) {
			a, ok := m["assignment"].(map[string]any)
			if !ok {
				t.Fatal("the handoff holds no assignment")
			}

			a["rules"] = []any{}
		})},
		// Guard under test: an upstream credential needs the upstream URL
		// of the assignment.
		{
			name: "upstream credential with no upstream URL",
			input: mutateHandoff(t, handoff, func(m map[string]any) {
				m["upstream"] = map[string]any{"username": "u", "password": "p"}
			}),
		},
	}

	for _, tc := range docCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if _, err := readProxyHandoff(strings.NewReader(tc.input)); !errors.Is(err, errProxyHandoff) {
				t.Errorf("readProxyHandoff = %v, want errProxyHandoff", err)
			}
		})
	}

	t.Run("a document of another shape", func(t *testing.T) {
		t.Parallel()

		_, err := readProxyHandoff(
			strings.NewReader(`{"assignment":{},"credential":"x","upstream":{}}`),
		)
		if !errors.Is(err, errProxyHandoff) {
			t.Errorf("readProxyHandoff = %v, want errProxyHandoff", err)
		}
	})
}

// mutateHandoff decodes the handoff document, applies edit and encodes it
// again.
func mutateHandoff(t *testing.T, doc string, edit func(map[string]any)) string {
	t.Helper()

	var m map[string]any
	if err := json.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatalf("decode the handoff: %v", err)
	}

	edit(m)

	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("encode the handoff: %v", err)
	}

	return string(raw)
}

// waitForProxyLine waits until out holds the line of the listening proxy and
// returns the bound address.
func waitForProxyLine(t *testing.T, out *lockedErr, prefix string) string {
	t.Helper()

	// 10 seconds at most: 500 tries with a wait of 20 ms.
	for range 500 {
		for line := range strings.SplitSeq(out.String(), "\n") {
			if _, addr, found := strings.Cut(line, "addr="); found && strings.HasPrefix(addr, prefix) {
				return strings.Fields(addr)[0]
			}
		}

		timer := time.NewTimer(20 * time.Millisecond)

		select {
		case <-t.Context().Done():
			timer.Stop()
			t.Fatal("the test ended before the proxy listened")
		case <-timer.C:
		}
	}

	t.Fatalf("the proxy did not log its address in time:\n%s", out.String())

	return ""
}

// connectStatus sends a CONNECT for target with the Proxy-Authorization line
// of credential to the job proxy at addr, and returns the status of the
// answer. A failed dial or answer fails the test.
func connectStatus(t *testing.T, addr, credential, target string) int {
	t.Helper()

	var d net.Dialer

	c, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("dial the job proxy: %v", err)
	}

	t.Cleanup(func() {
		if cerr := c.Close(); cerr != nil {
			t.Errorf("close: %v", cerr)
		}
	})

	head := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if credential != "" {
		head += "Proxy-Authorization: Basic " + basicOf("claim", credential) + "\r\n"
	}

	if _, err = io.WriteString(c, head+"\r\n"); err != nil {
		t.Fatalf("write the CONNECT: %v", err)
	}

	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}

	if err := resp.Body.Close(); err != nil {
		t.Errorf("close the body: %v", err)
	}

	return resp.StatusCode
}

// basicOf returns the value of a Proxy-Authorization header line for user and
// password, with the prefix "Basic ".
func basicOf(user, password string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
}
