//go:build e2e

package e2e_test

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/runnerproxysvc"
)

// routeProxyUpstream is the upstream proxy that the scenario saves for the
// pool, and routeProxyUser and routeProxyPassword its credential.
const (
	routeProxyUpstream = "http://upstream.example.test:3128"
	routeProxyUser     = "upstream-user"
	routeProxyPassword = "upstream-secret-password"
)

// routeProxyCredential is the session credential that the scenario makes for
// the job proxy of the claim, as the coordinator does.
const routeProxyCredential = "route-scenario-credential-0123456789abcdef"

// TestJobProxySandboxRoute runs a job on a unit with proxy rules and drives
// the two real binaries of the change: the launcher binary in proxy mode
// serves the job proxy of the claim, and the launcher binary in run mode ends
// the claim closed with the reason network-not-isolated and the exit code 72
// when a direct connection to the server opens. The session open of the claim
// goes through the client of the runner protocol, with the credential of the
// runner key.
func TestJobProxySandboxRoute(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)

			jobProxySandboxRouteScenario(t, env)
		})
	}
}

// jobProxySandboxRouteScenario runs the scenario on env.
func jobProxySandboxRouteScenario(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()

	c := claimAPhase(t, env)

	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "save the proxy settings of the pool", Method: http.MethodPut,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools/" + c.pool + "/proxy-settings",
		Body: `{"allowedRanges":["10.20.0.0/16"],"upstreamProxy":"` + routeProxyUpstream + `",` +
			`"upstreamCredential":{"username":"` + routeProxyUser + `","password":"` + routeProxyPassword + `"}}`,
		Want: http.StatusOK, Scheme: "token", Check: nil,
	}, map[string]string{"Content-Type": "application/json"})

	// Only a unit with proxy rules gets the upstream credential.
	saveNamespaceProxyRule(t, env)

	// The client of the runner protocol opens the proxy session of the claim:
	// the proxy handoff token with the runner key, the session exchange, and
	// the credential of the upstream proxy of the pool.
	opened, err := c.runner.Opener().Open(ctx, c.operation)
	if err != nil {
		t.Fatalf("open the proxy session of the claim: %v", err)
	}

	if opened.Assignment.Unit == "" || opened.Assignment.RulesDigest == "" ||
		opened.Assignment.UpstreamURL != routeProxyUpstream {
		t.Fatalf("assignment = %+v, want the settings of the pool", opened.Assignment)
	}

	if opened.Upstream == nil || opened.Upstream.Username != routeProxyUser {
		t.Fatalf("upstream credential = %+v, want the credential of the pool", opened.Upstream)
	}

	bin := buildLauncherBinary(t)

	jobProxySandboxProxyMode(t, bin, &opened)
	jobProxySandboxForwarder(t, bin, &opened)
	jobProxySandboxProbe(t, bin, env)
}

// jobProxySandboxProxyMode starts the real launcher binary in proxy mode, as
// the coordinator does: the handoff document holds the assignment of the
// claim, the session credential of the proxy, and the credential of the
// upstream proxy. The document names the server by a DNS name, as a server on
// a public name is named; the test server sits on the loopback, and no rule
// may name a loopback address.
func jobProxySandboxProxyMode(t *testing.T, bin string, opened *runnerproxysvc.Opened) {
	t.Helper()

	document := proxyHandoffDocument(t, opened, routeProxyCredential)

	stderr := &routeBuffer{mu: sync.Mutex{}, b: strings.Builder{}}

	cmd := exec.CommandContext(t.Context(), bin, "proxy", "--listen", "127.0.0.1:0")
	cmd.Stdin = strings.NewReader(document)
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start the launcher proxy mode: %v", err)
	}

	if os.Geteuid() == 0 {
		jobProxySandboxProxyRefusal(t, cmd, stderr)

		return
	}

	jobProxySandboxProxyServes(t, cmd, stderr)
}

// jobProxySandboxProxyRefusal proves the refusal of the proxy mode on a host
// whose tests run as root: the proxy runs as a user of its own, and a user
// with every capability is not a user of its own.
func jobProxySandboxProxyRefusal(t *testing.T, cmd *exec.Cmd, stderr *routeBuffer) {
	t.Helper()

	t.Log("this host runs the suite as root, so the scenario proves the refusal of the proxy mode")

	if err := cmd.Wait(); err == nil {
		t.Fatal("the launcher proxy mode started as root, want a refusal")
	}

	if out := stderr.String(); !strings.Contains(out, "user of its own") {
		t.Errorf("the stderr of the proxy mode = %q, want the refusal of root", out)
	}
}

// jobProxySandboxProxyServes waits for the bound address of the proxy,
// drives the three layers of a request through it, and stops the mode with
// SIGTERM, as the coordinator does after the sandbox ends.
func jobProxySandboxProxyServes(t *testing.T, cmd *exec.Cmd, stderr *routeBuffer) {
	t.Helper()

	addr := routeWaitFor(t, stderr, "addr=", "127.0.0.1:")

	// A connection with no session credential gets 407.
	status := routeConnect(t.Context(), t, addr, "", "allowedhost.jobproxy.test:80")
	if status != http.StatusProxyAuthRequired {
		t.Errorf("CONNECT with no credential = %d, want 407", status)
	}

	// A connection with the credential, for a host that no rule names, gets
	// 403.
	status = routeConnect(t.Context(), t, addr, routeProxyCredential, "otherhost.jobproxy.test:80")
	if status != http.StatusForbidden {
		t.Errorf("CONNECT to a host with no rule = %d, want 403", status)
	}

	// A connection with the credential, for the host of the rule, passes the
	// session check and the rule. The host of the test does not resolve, so
	// the dial answers 502 with the fixed reason resolve-failed.
	status = routeConnect(t.Context(), t, addr, routeProxyCredential, "allowedhost.jobproxy.test:80")
	if status != http.StatusBadGateway {
		t.Errorf("CONNECT to the host of the rule = %d, want 502 from the dial", status)
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("stop the launcher proxy mode: %v", err)
	}

	err := cmd.Wait()
	out := stderr.String()

	if err != nil {
		t.Fatalf("the launcher proxy mode did not end with 0: %v\n%s", err, out)
	}

	// The blocked lines are flushed when the mode stops, so they are read
	// after the end of the mode.
	for _, want := range []string{
		"blocked by the job proxy: CONNECT allowedhost.jobproxy.test: session-refused",
		"blocked by the job proxy: CONNECT otherhost.jobproxy.test: no-rule-host",
		"blocked by the job proxy: CONNECT allowedhost.jobproxy.test: resolve-failed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the stderr of the proxy mode = %q, want it to hold %q", out, want)
		}
	}

	for _, secret := range []string{routeProxyCredential, routeProxyPassword} {
		if strings.Contains(out, secret) {
			t.Errorf("the stderr of the proxy mode holds the secret %q", routeMask(secret))
		}
	}
}

// jobProxySandboxForwarder starts the real launcher binary twice, as on a host
// with a sandbox that has no network: the job proxy listens on a Unix socket,
// and the forwarder carries the loopback address of the steps to it. The rules
// of the claim apply to each request that comes over the socket.
func jobProxySandboxForwarder(t *testing.T, bin string, opened *runnerproxysvc.Opened) {
	t.Helper()

	if os.Geteuid() == 0 {
		t.Log("this host runs the suite as root, and the proxy mode refuses root, so the forwarder step does not run")

		return
	}

	socket := routeSocketPath(t)

	proxy, proxyErr := routeStart(t, bin, "proxy", proxyHandoffDocument(t, opened, routeProxyCredential),
		"--listen-socket", socket)
	routeWaitFor(t, proxyErr, "addr=", socket)

	forward, forwardErr := routeStart(t, bin, "forward", "", "--listen", "127.0.0.1:0", "--socket", socket)
	addr := routeWaitFor(t, forwardErr, "addr=", "127.0.0.1:")

	for _, tc := range []struct {
		name, credential, target string
		want                     int
	}{
		{"no credential", "", "allowedhost.jobproxy.test:80", http.StatusProxyAuthRequired},
		{"a host with no rule", routeProxyCredential, "otherhost.jobproxy.test:80", http.StatusForbidden},
		// The host of the rule passes the session check and the rule, and
		// fails only at the dial, because it does not resolve.
		{"the host of the rule", routeProxyCredential, "allowedhost.jobproxy.test:80", http.StatusBadGateway},
	} {
		if got := routeConnect(t.Context(), t, addr, tc.credential, tc.target); got != tc.want {
			t.Errorf("CONNECT through the forwarder, %s = %d, want %d", tc.name, got, tc.want)
		}
	}

	routeStop(t, forward, forwardErr)
	routeStop(t, proxy, proxyErr)

	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket is still there after the stop: %v", err)
	}
}

// makeRouteDir makes a directory with a short path. The path of a Unix socket
// has a small limit, and the path of t.TempDir holds the name of the test.
func makeRouteDir() (string, error) {
	dir, err := os.MkdirTemp("", "fw")
	if err != nil {
		return "", fmt.Errorf("make a directory: %w", err)
	}

	return dir, nil
}

// routeSocketPath returns a path for a new Unix socket.
func routeSocketPath(t *testing.T) string {
	t.Helper()

	dir, err := makeRouteDir()
	if err != nil {
		t.Fatalf("make the socket directory: %v", err)
	}

	t.Cleanup(func() {
		if rerr := os.RemoveAll(dir); rerr != nil {
			t.Errorf("remove the socket directory: %v", rerr)
		}
	})

	return dir + "/proxy.sock"
}

// routeStart starts the launcher binary in mode with flags, no proxy variable
// and stdin as its standard input.
func routeStart(t *testing.T, bin, mode, stdin string, flags ...string) (*exec.Cmd, *routeBuffer) {
	t.Helper()

	out := &routeBuffer{mu: sync.Mutex{}, b: strings.Builder{}}

	cmd := exec.CommandContext(t.Context(), bin)
	cmd.Args = append(append(cmd.Args, mode), flags...)
	cmd.Env = routeEnvWithoutProxies()
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stderr = out

	if err := cmd.Start(); err != nil {
		t.Fatalf("start the launcher mode %s: %v", mode, err)
	}

	return cmd, out
}

// routeStop stops a mode of the launcher with SIGTERM, and wants the exit code
// 0 and no session credential in its stderr.
func routeStop(t *testing.T, cmd *exec.Cmd, out *routeBuffer) {
	t.Helper()

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("stop the launcher: %v", err)
	}

	if err := cmd.Wait(); err != nil {
		t.Fatalf("the launcher did not end with 0: %v\n%s", err, out.String())
	}

	if strings.Contains(out.String(), routeProxyCredential) {
		t.Error("the stderr of the launcher holds the session credential")
	}
}

// jobProxySandboxProbe starts the real launcher binary in run mode, with the
// proxy variables of a proxied claim and a server whose direct connection
// opens: the probe ends the claim closed with the reason
// network-not-isolated and the exit code 72, and no step runs. A plain host
// has no drop rule, so the connection opens, as on a host with a wrong rule.
func jobProxySandboxProbe(t *testing.T, bin string, env *e2e.Env) {
	t.Helper()

	var stderr strings.Builder

	// The probe runs before the launcher prepares its directories, so the
	// names of the directories only have to pass the command line check.
	workDir := t.TempDir()

	cmd := exec.CommandContext(t.Context(), bin, "run")
	cmd.Args = append(cmd.Args, "--server", env.URL, "--handoff", "stdin",
		"--work-dir", workDir, "--secrets-dir", "/tmp/dp-route")
	cmd.Env = append(routeEnvWithoutProxies(), "HTTPS_PROXY=http://claim:"+routeProxyCredential+"@10.20.0.1:3128")
	cmd.Stderr = &stderr

	err := cmd.Run()

	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("run the launcher run mode: %v\n%s", err, stderr.String())
	}

	if code := exit.ExitCode(); code != 72 {
		t.Fatalf("the run mode ended with %d, want 72\n%s", code, stderr.String())
	}

	out := stderr.String()

	if !strings.Contains(out, "network-not-isolated") {
		t.Errorf("the stderr of the run mode = %q, want the reason network-not-isolated", out)
	}

	if strings.Contains(out, routeProxyCredential) {
		t.Error("the stderr of the run mode holds the session credential")
	}
}

// proxyHandoffDocument returns the handoff document of the claim, as the
// coordinator writes it to the standard input of the proxy mode.
func proxyHandoffDocument(t *testing.T, opened *runnerproxysvc.Opened, credential string) string {
	t.Helper()

	doc := map[string]any{
		"assignment": map[string]any{
			"namespace":     opened.Assignment.Namespace,
			"unit":          opened.Assignment.Unit,
			"operation":     opened.Assignment.Operation,
			"rules":         proxyHandoffRules(),
			"rulesDigest":   opened.Assignment.RulesDigest,
			"serverHost":    "dustpan.test:9443",
			"allowedRanges": opened.Assignment.AllowedRanges,
			"upstreamURL":   opened.Assignment.UpstreamURL,
		},
		"credential": credential,
		// The server of the document does not resolve, so no record leaves the
		// proxy. The test reads the job log only.
		"session": map[string]any{
			"server": "https://dustpan.test:9443", "id": "rps-route", "seed": make([]byte, ed25519.SeedSize),
		},
		"upstream": map[string]any{
			"username": opened.Upstream.Username,
			"password": opened.Upstream.Password,
		},
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("encode the handoff document: %v", err)
	}

	return string(raw)
}

// proxyHandoffRules returns the rules of the handoff document: one tunnel
// rule for a host that no host of the test resolves, and no rule for the
// loopback, which the outbound guard refuses.
func proxyHandoffRules() []map[string]any {
	return []map[string]any{{
		"scope": "unit", "id": "allow-target", "operations": []string{"plan"},
		"host": "allowedhost.jobproxy.test", "port": 80, "mode": "tunnel", "methods": nil, "paths": nil,
		"credential": "", "clientCertificate": "", "serverTrust": "system",
	}}
}

// routeBuffer is a stderr sink that the proxy process and the test share.
type routeBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *routeBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	n, err := w.b.Write(p)
	if err != nil {
		return n, fmt.Errorf("write the stderr of the proxy mode: %w", err)
	}

	return n, nil
}

func (w *routeBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.b.String()
}

// routeWaitFor waits until out holds a line whose key value starts with
// prefix, and returns the value.
func routeWaitFor(t *testing.T, out *routeBuffer, key, prefix string) string {
	t.Helper()

	// 30 seconds at most: 1500 tries with a wait of 20 ms.
	for range 1500 {
		for line := range strings.SplitSeq(out.String(), "\n") {
			if _, addr, found := strings.Cut(line, key); found && strings.HasPrefix(addr, prefix) {
				return strings.Fields(addr)[0]
			}
		}

		timer := time.NewTimer(20 * time.Millisecond)

		select {
		case <-t.Context().Done():
			timer.Stop()
			t.Fatal("the test ended before the launcher proxy listened")
		case <-timer.C:
		}
	}

	t.Fatalf("the launcher proxy did not log its address in time:\n%s", out.String())

	return ""
}

// routeConnect sends a CONNECT for target with the Proxy-Authorization line
// of credential to the job proxy at addr, and returns the status of the
// answer. A failed dial or answer fails the test.
func routeConnect(ctx context.Context, t *testing.T, addr, credential, target string) int {
	t.Helper()

	var d net.Dialer

	c, err := d.DialContext(ctx, "tcp", addr)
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
		head += "Proxy-Authorization: Basic " + routeBasic("claim", credential) + "\r\n"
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

// routeBasic returns the value of a Proxy-Authorization header line.
func routeBasic(user, password string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
}

// routeEnvWithoutProxies returns the environment of the test process without
// a proxy variable, so that the child of the test gets only the variables of
// the scenario.
func routeEnvWithoutProxies() []string {
	environ := os.Environ()
	out := make([]string, 0, len(environ))

	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if routeIsProxyVar(name) {
			continue
		}

		out = append(out, kv)
	}

	return out
}

// routeIsProxyVar reports whether name is one of the variables of a proxy or
// of its no-proxy list.
func routeIsProxyVar(name string) bool {
	switch name {
	case "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "NO_PROXY", "no_proxy":
		return true
	default:
		return false
	}
}

// routeMask returns the length of a secret for a message, and never the
// secret.
func routeMask(secret string) string {
	return "<secret of " + strconv.Itoa(len(secret)) + " bytes>"
}
