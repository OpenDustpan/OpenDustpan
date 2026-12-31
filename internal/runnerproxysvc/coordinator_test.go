package runnerproxysvc_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

var errSandboxDown = errors.New("the sandbox host is down ZQ9-lib-text")

// fakeSandbox is a runner.Sandbox that starts no process and sets no route. It
// records each spec, and it runs a fake launcher for each start.
type fakeSandboxOf[H runner.SandboxHandle] struct {
	iso      runner.Isolation
	startErr error
	// onStart runs inside Start, before the handle returns: the job proxy of
	// the claim must run at that time.
	onStart func(spec runner.SandboxSpec)
	// launcher is the fake launcher of the handle. It runs in Wait. A nil
	// launcher waits for Destroy or for the end that the test sends.
	launcher func(ctx context.Context, spec runner.SandboxSpec) int

	starts atomic.Int32

	mu    sync.Mutex
	specs []runner.SandboxSpec
	last  *fakeHandle
}

// fakeSandbox is the fake with the handle type of the port. The type
// parameter lets Start return the handle type with no named interface result
// in the source of the method.
type fakeSandbox = fakeSandboxOf[runner.SandboxHandle]

var errBadEnv = errors.New("the sandbox spec breaks the port contract")

var errBadHandle = errors.New("the fake handle is not the handle type")

func newFakeSandbox(iso runner.Isolation) *fakeSandbox {
	return &fakeSandbox{
		iso: iso, startErr: nil, onStart: nil, launcher: nil, starts: atomic.Int32{}, mu: sync.Mutex{},
		specs: nil, last: nil,
	}
}

func (f *fakeSandboxOf[H]) Isolation() runner.Isolation { return f.iso }

func (f *fakeSandboxOf[H]) Check(context.Context) error { return nil }

func (f *fakeSandboxOf[H]) Start(_ context.Context, spec runner.SandboxSpec, _ io.Reader) (H, error) {
	var none H

	f.starts.Add(1)

	// The port contract of the spec: the credential is never in Args, and the
	// coordinator puts no variable in Env except the four proxy variables.
	if err := checkSpecEnv(spec); err != nil {
		return none, err
	}

	f.mu.Lock()
	f.specs = append(f.specs, spec)
	f.mu.Unlock()

	if f.onStart != nil {
		f.onStart(spec)
	}

	if f.startErr != nil {
		return none, f.startErr
	}

	h := &fakeHandle{
		spec: spec, launcher: f.launcher, ended: make(chan struct{}), destroyed: atomic.Bool{},
		destroyErr: nil, endOnce: sync.Once{}, code: 0,
	}

	f.mu.Lock()
	f.last = h
	f.mu.Unlock()

	out, ok := any(h).(H)
	if !ok {
		return none, errBadHandle
	}

	return out, nil
}

// checkSpecEnv refuses a spec with the session credential in Args or with a
// variable in Env that is not one of the four proxy variables.
func checkSpecEnv(spec runner.SandboxSpec) error {
	allowed := map[string]bool{
		"HTTP_PROXY": true, "HTTPS_PROXY": true, "http_proxy": true, "https_proxy": true,
	}

	credential := ""

	for _, kv := range spec.Env {
		name, value, _ := strings.Cut(kv, "=")
		if !allowed[name] {
			return fmt.Errorf("%w: %s", errBadEnv, name)
		}

		if u, err := url.Parse(value); err == nil && u.User != nil {
			credential, _ = u.User.Password()
		}
	}

	if credential != "" && strings.Contains(strings.Join(spec.Args, "\x00"), credential) {
		return fmt.Errorf("%w: the credential is in Args", errBadEnv)
	}

	return nil
}

// TestFakeSandboxChecksSpec checks that the fake sandbox refuses a spec that
// breaks the port contract, so that a coordinator that breaks it fails the
// tests that use the fake.
func TestFakeSandboxChecksSpec(t *testing.T) {
	t.Parallel()

	u := url.URL{Scheme: "http", User: url.UserPassword("job", "s3cr3t-cred"), Host: "10.0.0.1:3128"}
	proxyURL := u.String()
	good := []string{
		"HTTP_PROXY=" + proxyURL, "HTTPS_PROXY=" + proxyURL, "http_proxy=" + proxyURL, "https_proxy=" + proxyURL,
	}

	cases := []struct {
		name string
		env  []string
		args []string
		ok   bool
	}{
		{name: "four proxy variables", env: good, args: []string{"run"}, ok: true},
		{name: "no variable", env: nil, args: []string{"run"}, ok: true},
		{name: "another variable", env: append(slices.Clone(good), "TEAM=acme"), args: []string{"run"}, ok: false},
		{name: "only another variable", env: []string{"TEAM=acme"}, args: []string{"run"}, ok: false},
		{name: "credential in Args", env: good, args: []string{"run", "--token=s3cr3t-cred"}, ok: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			spec := runner.SandboxSpec{
				Name: "claim-a", Image: "img", Args: tc.args, Env: tc.env, ProxySocket: "",
				Deadline: 0, Grace: 0, MemoryVolumeSize: 0, CPU: 0, Memory: 0, StepUID: 0, StepGID: 0,
			}

			err := checkSpecEnv(spec)
			if tc.ok && err != nil {
				t.Errorf("checkSpecEnv = %v; want nil", err)
			}

			if !tc.ok && !errors.Is(err, errBadEnv) {
				t.Errorf("checkSpecEnv = %v; want errBadEnv", err)
			}
		})
	}
}

func (f *fakeSandboxOf[H]) spec(t *testing.T) runner.SandboxSpec {
	t.Helper()

	f.mu.Lock()
	defer f.mu.Unlock()

	if len(f.specs) == 0 {
		t.Fatal("the sandbox did not start")
	}

	return f.specs[len(f.specs)-1]
}

func (f *fakeSandboxOf[H]) handle(t *testing.T) *fakeHandle {
	t.Helper()

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.last == nil {
		t.Fatal("the sandbox has no handle")
	}

	return f.last
}

// fakeHandle is one fake sandbox.
type fakeHandle struct {
	spec      runner.SandboxSpec
	launcher  func(ctx context.Context, spec runner.SandboxSpec) int
	ended     chan struct{}
	destroyed atomic.Bool
	// destroyErr is the error that Destroy returns.
	destroyErr error
	endOnce    sync.Once
	code       int
}

// End ends the fake launcher with code.
func (h *fakeHandle) End(code int) {
	h.endOnce.Do(func() {
		h.code = code
		close(h.ended)
	})
}

func (h *fakeHandle) Wait(ctx context.Context) (int, error) {
	if h.launcher != nil {
		h.End(h.launcher(ctx, h.spec))
	}

	select {
	case <-h.ended:
		return h.code, nil
	case <-ctx.Done():
		return -1, fmt.Errorf("wait: %w", ctx.Err())
	}
}

func (h *fakeHandle) Interrupt(context.Context) error { return nil }

func (h *fakeHandle) Destroy(context.Context) error {
	h.destroyed.Store(true)
	h.End(-1)

	return h.destroyErr
}

// fakeOpener is the proxy session open of the tests.
type fakeOpener struct {
	opened runnerproxysvc.Opened
	err    error
	calls  atomic.Int32

	// releaseErr is the error that Release returns, and releases holds the
	// requests of its calls.
	releaseErr error
	mu         sync.Mutex
	releases   []protocol.ReleaseRequest
}

func (f *fakeOpener) Release(_ context.Context, _ string, r protocol.ReleaseRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.releases = append(f.releases, r)

	return f.releaseErr
}

func (f *fakeOpener) Open(context.Context, string) (runnerproxysvc.Opened, error) {
	f.calls.Add(1)

	return f.opened, f.err
}

// released returns the requests of the calls of Release so far.
func (f *fakeOpener) released() []protocol.ReleaseRequest {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.releases)
}

func openerFor(rules ...protocol.ProxyRule) *fakeOpener {
	opened := runnerproxysvc.Opened{Assignment: assignment(rules...), Upstream: nil, Records: newSender()}

	return &fakeOpener{
		opened: opened, err: nil, calls: atomic.Int32{}, releaseErr: nil, mu: sync.Mutex{}, releases: nil,
	}
}

// coordinatorFor builds a coordinator for sb and op, with a socket directory
// of its own.
func coordinatorFor(t *testing.T, sb *fakeSandbox, op *fakeOpener) *runnerproxysvc.Coordinator {
	t.Helper()

	return coordinatorWithLog(t, sb, op, nil)
}

// makeShortDir makes a directory with a short path. The path of a Unix socket
// has a small limit, and the path of t.TempDir holds the name of the test.
func makeShortDir() (string, error) {
	dir, err := os.MkdirTemp("", "ps")
	if err != nil {
		return "", fmt.Errorf("make a directory: %w", err)
	}

	// The temporary directory of macOS is behind a symbolic link.
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return "", fmt.Errorf("resolve the directory: %w", err)
	}

	return dir, nil
}

// socketDir returns a new directory with a short path for the proxy sockets.
func socketDir(t *testing.T) string {
	t.Helper()

	dir, err := makeShortDir()
	if err != nil {
		t.Fatalf("make the socket directory: %v", err)
	}

	t.Cleanup(func() {
		if rerr := os.RemoveAll(dir); rerr != nil {
			t.Errorf("remove the socket directory: %v", rerr)
		}
	})

	return dir
}

// coordinatorWithLog is coordinatorFor with the logger of the coordinator. A
// nil logger keeps the default one.
func coordinatorWithLog(
	t *testing.T, sb *fakeSandbox, op *fakeOpener, logger *slog.Logger,
) *runnerproxysvc.Coordinator {
	t.Helper()

	res := answering([]string{"10.0.0.1"}, testHost, serverName)

	return runnerproxysvc.NewCoordinator(sb, op, socketDir(t), res).WithLogger(logger)
}

// launcherArgs returns the command line of the launcher for a claim. A step
// user gives its flags, like "--step-uid 3000 --step-gid 3000".
func launcherArgs(stepFlags string) []string {
	base := []string{
		"/dustpan/bin/dustpan-launcher",
		"run",
		"--server",
		"https://dustpan.example.com",
		"--handoff",
		"pipe",
	}

	return slices.Concat(base, strings.Fields(stepFlags))
}

// claimWith returns a claim with a spec that holds data of its own.
func claimWith(log io.Writer) *runnerproxysvc.Claim {
	return &runnerproxysvc.Claim{
		Operation: "plan",
		Spec: runner.SandboxSpec{
			Name: "claim-a", Image: "img", Args: launcherArgs(""), Env: nil, ProxySocket: "",
			Deadline: 0, Grace: 0, MemoryVolumeSize: 0, CPU: 0, Memory: 0, StepUID: 0, StepGID: 0,
		},
		Handoff: strings.NewReader("handoff"),
		Log:     log,
	}
}

// proxyAt is the way to a job proxy and the Proxy-Authorization header line of
// its claim. A socket that is not empty is the way, as for the forwarder in the
// sandbox. Else addr is.
type proxyAt struct {
	addr   string
	socket string
	auth   string
}

// proxyOf reads the address and the Proxy-Authorization line of the job proxy
// from the environment of a spec.
func proxyOf(t *testing.T, spec runner.SandboxSpec) proxyAt {
	t.Helper()

	for _, kv := range spec.Env {
		name, value, _ := strings.Cut(kv, "=")
		if name != "HTTPS_PROXY" {
			continue
		}

		u, err := url.Parse(value)
		if err != nil {
			t.Fatalf("HTTPS_PROXY: %v", err)
		}

		pw, _ := u.User.Password()

		return proxyAt{addr: u.Host, socket: spec.ProxySocket, auth: basicOf(pw)}
	}

	t.Fatal("the environment has no HTTPS_PROXY")

	return proxyAt{addr: "", socket: "", auth: ""}
}

// connectVia sends a CONNECT for target to the job proxy p and returns the
// status, or an error when the connection fails.
func connectVia(ctx context.Context, p proxyAt, target string) (int, error) {
	var d net.Dialer

	network, addr := "tcp", p.addr
	if p.socket != "" {
		network, addr = "unix", p.socket
	}

	c, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return 0, fmt.Errorf("dial the job proxy: %w", err)
	}

	defer closeQuiet(c)

	if _, err = io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n"+p.auth+"\r\n"); err != nil {
		return 0, fmt.Errorf("write: %w", err)
	}

	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return 0, fmt.Errorf("read: %w", err)
	}

	if err = resp.Body.Close(); err != nil {
		return 0, fmt.Errorf("close: %w", err)
	}

	return resp.StatusCode, nil
}

// TestCoordinatorStartsProxy checks the start of a proxied claim: the job
// proxy runs before the sandbox starts, the address and the session credential
// of the proxy are in the environment of the steps only, and the proxy stops
// when the sandbox ends.
//
// Guard under test: the order in Coordinator.Start (the proxy listens before
// Sandbox.Start). When the order changes, the CONNECT in onStart fails.
func TestCoordinatorStartsProxy(t *testing.T) {
	t.Parallel()

	// A proxied claim runs on an isolation kind that can run with
	// no network; the process isolation refuses it.
	sb := newFakeSandbox(runner.IsolationGVisor)

	var inStart int

	sb.onStart = func(spec runner.SandboxSpec) {
		// The proxy is live at the start of the sandbox, and it refuses a host
		// that no proxy rule names.
		got, err := connectVia(t.Context(), proxyOf(t, spec), "other.example:443")
		if err != nil || got != http.StatusForbidden {
			t.Errorf("CONNECT at start: %d, %v; want 403", got, err)
		}

		inStart = got
	}

	claim := claimWith(newLogBuf())

	ph, err := coordinatorFor(t, sb, openerFor(inspectRule(testHost, 443))).Start(t.Context(), claim)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	if !ph.Proxied() || inStart != http.StatusForbidden {
		t.Fatalf("proxied %v, status at start %d", ph.Proxied(), inStart)
	}

	spec := sb.spec(t)
	p := proxyOf(t, spec)

	checkOnlyEnvChanged(t, &claim.Spec, &spec, p.addr)

	sb.handle(t).End(0)

	out, err := ph.Wait(t.Context())
	if err != nil || out.Failed || out.ExitCode != 0 {
		t.Errorf("Wait = %+v, %v; want a phase that ended with 0", out, err)
	}

	if _, cerr := connectVia(t.Context(), p, "other.example:443"); cerr == nil {
		t.Error("the job proxy still serves after the phase ended")
	}
}

// checkOnlyEnvChanged checks that the step environment gets the four proxy
// variables and no other variable, and that nothing else in the spec changes.
// The proxy address is not in the arguments of the launcher.
func checkOnlyEnvChanged(t *testing.T, before, after *runner.SandboxSpec, addr string) {
	t.Helper()

	if len(after.Env) != 4 {
		t.Errorf("env %v", after.Env)
	}

	want := *before
	want.Env = after.Env
	want.ProxySocket = after.ProxySocket

	if !reflect.DeepEqual(*after, want) {
		t.Errorf("spec %+v, want only Env and ProxySocket changed", *after)
	}

	if strings.Contains(strings.Join(after.Args, " "), addr) {
		t.Error("the proxy address is in the arguments of the launcher")
	}
}

// TestCoordinatorClaimsAreSeparate checks that two claims get two job proxies
// with two sockets and two session credentials, and that the proxy of one
// claim refuses the credential of the other.
//
// Guard under test: newCredential in Coordinator.startProxy gives a new
// credential for each claim. When both claims get the same credential, the
// check of the status 407 fails.
func TestCoordinatorClaimsAreSeparate(t *testing.T) {
	t.Parallel()

	starts := make([]*fakeSandbox, 0, 2)
	phases := make([]*runnerproxysvc.Phase, 0, 2)

	for range 2 {
		sb := newFakeSandbox(runner.IsolationGVisor)

		ph, err := coordinatorFor(
			t,
			sb,
			openerFor(inspectRule(testHost, 443)),
		).Start(t.Context(), claimWith(newLogBuf()))
		if err != nil {
			t.Fatal(err)
		}

		starts = append(starts, sb)
		phases = append(phases, ph)
	}

	a, b := proxyOf(t, starts[0].spec(t)), proxyOf(t, starts[1].spec(t))

	if a.socket == b.socket || a.auth == b.auth {
		t.Error("two claims share a socket or a session credential")
	}

	got, err := connectVia(t.Context(), proxyAt{addr: a.addr, socket: a.socket, auth: b.auth}, "other.example:443")
	if err != nil || got != http.StatusProxyAuthRequired {
		t.Errorf("credential of another claim: %d, %v; want 407", got, err)
	}

	for i, sb := range starts {
		sb.handle(t).End(0)

		if _, err = phases[i].Wait(t.Context()); err != nil {
			t.Errorf("Wait: %v", err)
		}
	}
}

// openRefused is the refusal of the proxy session open with the code.
func openRefused(code string) error {
	return &runnerproxysvc.OpenError{Code: code}
}

// TestCoordinatorRefusedOpenFailsClaim checks the refusal of the proxy session
// open: the claim ends failed before any step starts, the proxy gets no rules,
// and the job log has one blocked line with the fixed reason and no text from
// the refusal.
//
// Guard under test: the error check after Opener.Open in Coordinator.Start.
// When it is removed, the sandbox starts with no proxy and the check
// "sandbox starts" fails.
func TestCoordinatorRefusedOpenFailsClaim(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err  error
		line string
	}{
		"rules-not-renderable": {openRefused(protocol.ErrorRulesNotRenderable), "rules-not-renderable"},
		"isolation-refused":    {openRefused(protocol.ErrorIsolationRefused), "isolation-refused"},
		"claim-lost":           {openRefused(protocol.ErrorClaimLost), "claim-lost"},
		"bad proof":            {openRefused(protocol.ErrorBadProof), "bad-proof"},
		"hostile code":         {openRefused("x\r\nforged " + probeText), "unavailable"},
		"transport error":      {errSandboxDown, "unavailable"},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			sb := newFakeSandbox(runner.IsolationGVisor)
			op := openerFor(inspectRule(testHost, 443))
			op.err = tt.err
			log := newLogBuf()

			ph, err := coordinatorFor(t, sb, op).Start(t.Context(), claimWith(log))
			if !errors.Is(err, runnerproxysvc.ErrClaimFailed) || ph != nil {
				t.Fatalf("Start = %v, %v; want ErrClaimFailed", ph, err)
			}

			if got := sb.starts.Load(); got != 0 {
				t.Errorf("sandbox starts %d, want 0", got)
			}

			if got := log.text(); got != blockedPrefix+"- -: "+tt.line+"\n" {
				t.Errorf("job log %q, want the fixed line for %q", got, tt.line)
			}
		})
	}
}

// TestCoordinatorRefusesBadPlan checks that an isolation kind that PlanStart
// does not know fails the claim before any step starts.
//
// Guard under test: the error check after PlanStart in Coordinator.Start.
func TestCoordinatorRefusesBadPlan(t *testing.T) {
	t.Parallel()

	sb := newFakeSandbox(runner.Isolation("docker"))
	log := newLogBuf()

	_, err := coordinatorFor(t, sb, openerFor(inspectRule(testHost, 443))).Start(t.Context(), claimWith(log))
	if !errors.Is(err, runnerproxysvc.ErrClaimFailed) || !errors.Is(err, runnerproxysvc.ErrIsolation) {
		t.Fatalf("Start = %v, want ErrClaimFailed and ErrIsolation", err)
	}

	if sb.starts.Load() != 0 {
		t.Error("the sandbox started")
	}

	if got := log.text(); got != blockedPrefix+"- -: start-failed\n" {
		t.Errorf("job log %q", got)
	}
}

// TestCoordinatorRefusesProcessProxyRules checks the refusal of the process
// isolation: a unit with proxy rules never starts on it. The claim fails
// before any step starts, with an error that wraps runner.ErrIsolation and
// names the unit, and no job proxy and no sandbox start.
//
// Guard under test: the refusal after PlanStart in Coordinator.Start. When it
// is removed, the proxy starts and the sandbox starts on the process
// isolation.
func TestCoordinatorRefusesProcessProxyRules(t *testing.T) {
	t.Parallel()

	sb := newFakeSandbox(runner.IsolationProcess)
	log := newLogBuf()

	_, err := coordinatorFor(t, sb, openerFor(inspectRule(testHost, 443))).Start(t.Context(), claimWith(log))
	if !errors.Is(err, runnerproxysvc.ErrClaimFailed) || !errors.Is(err, runner.ErrIsolation) {
		t.Fatalf("Start = %v, want ErrClaimFailed and runner.ErrIsolation", err)
	}

	if !strings.Contains(err.Error(), "acme/payments") {
		t.Errorf("the error %q does not name the unit", err)
	}

	if sb.starts.Load() != 0 {
		t.Error("the sandbox started")
	}

	if got := log.text(); got != blockedPrefix+"- -: start-failed\n" {
		t.Errorf("job log %q", got)
	}
}

// TestCoordinatorNoProxyWithoutRules checks the requirement "No proxy without
// rules": a unit with no proxy rules starts no proxy and leaves the sandbox
// spec as it is.
//
// Guard under test: the Plan.Proxy check in Coordinator.Start (Needed). When
// it is removed, the coordinator starts a proxy and changes the Env.
func TestCoordinatorNoProxyWithoutRules(t *testing.T) {
	t.Parallel()

	sb := newFakeSandbox(runner.IsolationProcess)
	log := newLogBuf()
	claim := claimWith(log)
	want := claim.Spec

	ph, err := coordinatorFor(t, sb, openerFor()).Start(t.Context(), claim)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	if ph.Proxied() {
		t.Error("the phase has a job proxy")
	}

	if got := sb.spec(t); !reflect.DeepEqual(got, want) {
		t.Errorf("spec %+v, want the spec of the claim %+v", got, want)
	}

	if log.text() != "" {
		t.Errorf("job log %q, want empty", log.text())
	}

	sb.handle(t).End(0)

	if out, werr := ph.Wait(t.Context()); werr != nil || out.Failed {
		t.Errorf("Wait = %+v, %v", out, werr)
	}
}

// TestProxyStartFailure checks the requirement "Proxy start failure": a proxy
// that fails to start (an assignment that it cannot apply) ends the claim
// failed before any step starts, with the fixed reason in the job log.
//
// Guard under test: the error check after startProxy in Coordinator.Start.
// When it is removed, the sandbox starts with no proxy.
func TestProxyStartFailure(t *testing.T) {
	t.Parallel()

	bad := inspectRule(testHost, 443)
	bad.Mode = "bogus"

	sb := newFakeSandbox(runner.IsolationGVisor)
	log := newLogBuf()

	_, err := coordinatorFor(t, sb, openerFor(bad)).Start(t.Context(), claimWith(log))
	if !errors.Is(err, runnerproxysvc.ErrClaimFailed) || !errors.Is(err, runnerproxysvc.ErrAssignment) {
		t.Fatalf("Start = %v, want ErrClaimFailed and ErrAssignment", err)
	}

	if sb.starts.Load() != 0 {
		t.Error("the sandbox started with no proxy")
	}

	if got := log.text(); got != blockedPrefix+"- -: start-failed\n" {
		t.Errorf("job log %q", got)
	}
}

// TestProxyStartFailureSandbox checks that a sandbox that fails to start after
// the proxy ends the claim failed, and that no proxy is left: the address
// serves nothing, and nothing falls back to a direct route.
//
// Guard under test: the stop of the proxy after a failed Sandbox.Start. When it
// is removed, the address still serves and the connection check fails.
func TestProxyStartFailureSandbox(t *testing.T) {
	t.Parallel()

	sb := newFakeSandbox(runner.IsolationGVisor)
	sb.startErr = errSandboxDown

	var p proxyAt

	sb.onStart = func(spec runner.SandboxSpec) { p = proxyOf(t, spec) }

	log := newLogBuf()

	_, err := coordinatorFor(t, sb, openerFor(inspectRule(testHost, 443))).Start(t.Context(), claimWith(log))
	if !errors.Is(err, runnerproxysvc.ErrClaimFailed) {
		t.Fatalf("Start = %v, want ErrClaimFailed", err)
	}

	if _, err = connectVia(t.Context(), p, "other.example:443"); err == nil {
		t.Error("the job proxy of the failed claim still serves")
	}

	if got := log.text(); got != blockedPrefix+"- -: start-failed\n" || strings.Contains(got, "ZQ9") {
		t.Errorf("job log %q", got)
	}
}

// TestProxyStartFailureNoLog checks that a claim with no job log fails closed
// before the proxy and the sandbox start.
func TestProxyStartFailureNoLog(t *testing.T) {
	t.Parallel()

	sb := newFakeSandbox(runner.IsolationProcess)

	_, err := coordinatorFor(t, sb, openerFor(inspectRule(testHost, 443))).Start(t.Context(), claimWith(nil))
	if !errors.Is(err, runnerproxysvc.ErrNoLog) || sb.starts.Load() != 0 {
		t.Errorf("Start = %v, starts %d; want ErrNoLog and no start", err, sb.starts.Load())
	}
}

// TestProxyLossMidPhase checks the requirement "Proxy loss mid-phase": when
// the job proxy stops during the phase, the sandbox is destroyed, the phase
// ends failed with the reason proxy-lost, the job log has one blocked line,
// and the address of the proxy serves nothing.
//
// Guard under test: the lost channel in Phase.Wait. When it is removed, Wait
// blocks until the sandbox ends on its own, and the test times out.
func TestProxyLossMidPhase(t *testing.T) {
	t.Parallel()

	sb := newFakeSandbox(runner.IsolationGVisor)
	log := newLogBuf()

	ph, err := coordinatorFor(t, sb, openerFor(inspectRule(testHost, 443))).Start(t.Context(), claimWith(log))
	if err != nil {
		t.Fatal(err)
	}

	p := proxyOf(t, sb.spec(t))

	if err = ph.ProxyForTest().Close(); err != nil {
		t.Fatalf("stop the proxy: %v", err)
	}

	out, err := ph.Wait(t.Context())
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}

	if !out.Failed || out.Reason != runnerproxysvc.ReasonProxyLost {
		t.Errorf("outcome %+v, want failed with proxy-lost", out)
	}

	if !sb.handle(t).destroyed.Load() {
		t.Error("the sandbox was not destroyed")
	}

	if got := log.text(); got != blockedPrefix+"- -: proxy-lost\n" {
		t.Errorf("job log %q", got)
	}

	if _, cerr := connectVia(t.Context(), p, "other.example:443"); cerr == nil {
		t.Error("the address of the lost proxy still serves")
	}
}

// TestLauncherTunnelLoss checks the requirement "Launcher tunnel loss": the
// fake launcher polls the server host through the proxy, the proxy stops, the
// poll fails closed, and the phase ends failed. The launcher has no other
// address than the proxy, so it has no direct way to the server.
//
// Guard under test: the exit code of the launcher counts in Phase.Wait
// (Failed is true for a code that is not zero).
func TestLauncherTunnelLoss(t *testing.T) {
	t.Parallel()

	sb := newFakeSandbox(runner.IsolationGVisor)
	polled := make(chan struct{})
	lost := make(chan struct{})

	var polls, failedPolls atomic.Int32

	sb.launcher = func(ctx context.Context, spec runner.SandboxSpec) int {
		p := proxyOf(t, spec)

		for {
			_, err := connectVia(ctx, p, serverName+":9443")
			if err != nil {
				failedPolls.Add(1)

				return 1
			}

			if polls.Add(1) == 1 {
				close(polled)
				<-lost
			}
		}
	}

	log := newLogBuf()

	ph, err := coordinatorFor(t, sb, openerFor(inspectRule(testHost, 443))).Start(t.Context(), claimWith(log))
	if err != nil {
		t.Fatal(err)
	}

	type end struct {
		out runnerproxysvc.Outcome
		err error
	}

	done := make(chan end, 1)

	go func() {
		out, werr := ph.Wait(t.Context())
		done <- end{out, werr}
	}()

	<-polled

	if err = ph.ProxyForTest().Close(); err != nil {
		t.Fatal(err)
	}

	close(lost)

	e := <-done
	if e.err != nil || !e.out.Failed {
		t.Errorf("Wait = %+v, %v; want a failed phase", e.out, e.err)
	}

	if polls.Load() < 1 {
		t.Error("the launcher never polled through the proxy")
	}
}

// wantRefusedStart checks a claim that the coordinator refused for its step
// user: the error, no Open, no sandbox start and the one blocked line.
func wantRefusedStart(t *testing.T, sb *fakeSandbox, op *fakeOpener, log *logBuf, err error) {
	t.Helper()

	if !errors.Is(err, runnerproxysvc.ErrClaimFailed) || !errors.Is(err, runnerproxysvc.ErrStepUserRefused) {
		t.Fatalf("Start = %v; want ErrClaimFailed and ErrStepUserRefused", err)
	}

	if op.calls.Load() != 0 || sb.starts.Load() != 0 {
		t.Errorf("Open calls %d and sandbox starts %d, want 0 and 0", op.calls.Load(), sb.starts.Load())
	}

	if got := log.text(); got != blockedPrefix+"- -: start-failed\n" {
		t.Errorf("job log %q, want one blocked line with start-failed", got)
	}
}

// TestCoordinatorRefusesAStepUserMismatch gives claims whose step user is not
// valid for the isolation, or differs between the spec and the command line.
// Each claim fails with ErrStepUserRefused before the proxy session opens: no
// Open, no proxy and no sandbox start, and the job log has one blocked line
// with the reason start-failed. A matching claim on gvisor starts once.
//
// Removal test: remove the two checks at the top of Start, and the fake
// Opener is called.
func TestCoordinatorRefusesAStepUserMismatch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		iso      runner.Isolation
		args     []string
		uid, gid uint32
		ok       bool
	}{
		{"mismatch", runner.IsolationGVisor, launcherArgs("--step-uid 0 --step-gid 3000"), 3000, 3000, false},
		{"spec user with no flags", runner.IsolationFirecracker, launcherArgs(""), 3000, 3000, false},
		{"kubernetes", runner.IsolationKubernetes, launcherArgs("--step-uid 3000 --step-gid 3000"), 3000, 3000, false},
		{"process", runner.IsolationProcess, launcherArgs("--step-uid 3000 --step-gid 3000"), 3000, 3000, false},
		{"user 0", runner.IsolationGVisor, launcherArgs("--step-uid 0 --step-gid 3000"), 0, 3000, false},
		{"matching values", runner.IsolationGVisor, launcherArgs("--step-uid 3000 --step-gid 3000"), 3000, 3000, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sb := newFakeSandbox(tt.iso)
			op := openerFor()
			log := newLogBuf()
			claim := claimWith(log)
			claim.Spec.Args, claim.Spec.StepUID, claim.Spec.StepGID = tt.args, tt.uid, tt.gid

			ph, err := coordinatorFor(t, sb, op).Start(t.Context(), claim)
			if tt.ok {
				if err != nil || ph == nil || sb.starts.Load() != 1 {
					t.Fatalf("Start = %v, %v with %d starts, want one start", ph, err, sb.starts.Load())
				}

				return
			}

			if ph != nil {
				t.Fatalf("Start gave a phase %v for a refused claim", ph)
			}

			wantRefusedStart(t, sb, op, log, err)
		})
	}
}

// releaseMessage is the log message of a release that failed.
const releaseMessage = "the release of the claim failed, and the claim ends when its lease expires"

var errReleaseDown = errors.New("the release server is down")

// mismatchClaim returns a claim on gvisor whose command line names another step
// user than its spec.
func mismatchClaim() *runnerproxysvc.Claim {
	claim := claimWith(newLogBuf())
	claim.Spec.Args, claim.Spec.StepUID, claim.Spec.StepGID = launcherArgs("--step-uid 0 --step-gid 3000"), 3000, 3000

	return claim
}

// TestCoordinatorReleasesARefusedStepUser proves that a claim with a step user
// that the coordinator refuses goes back to the server with step-user-refused
// and no exit code.
//
// Removal test: remove the release call, and the count of releases is 0.
func TestCoordinatorReleasesARefusedStepUser(t *testing.T) {
	t.Parallel()

	sb := newFakeSandbox(runner.IsolationGVisor)
	op := openerFor()

	_, err := coordinatorFor(t, sb, op).Start(t.Context(), mismatchClaim())
	if !errors.Is(err, runnerproxysvc.ErrStepUserRefused) {
		t.Fatalf("Start = %v, want ErrStepUserRefused", err)
	}

	got := op.released()
	if len(got) != 1 || got[0].Reason != "step-user-refused" || got[0].ExitCode != nil {
		t.Fatalf("releases = %+v, want one step-user-refused with no exit code", got)
	}
}

// TestCoordinatorReleasesALauncherExit proves that an exit code with the
// disposition release gives the claim back with launcher-exit and the code.
func TestCoordinatorReleasesALauncherExit(t *testing.T) {
	t.Parallel()

	for _, code := range []int{64, 65, 66, 67} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			t.Parallel()

			out, op := runToExit(t, code, nil)
			got := op.released()

			if len(got) != 1 || got[0].Reason != "launcher-exit" || got[0].ExitCode == nil || *got[0].ExitCode != code {
				t.Fatalf("releases = %+v, want one launcher-exit with %d", got, code)
			}

			if !out.Released || out.ExitCode != code {
				t.Fatalf("Outcome = %+v, want released with %d", out, code)
			}
		})
	}
}

// TestCoordinatorKeepsAClaimAfterAnotherExit proves that an exit code with no
// disposition release gives nothing back.
func TestCoordinatorKeepsAClaimAfterAnotherExit(t *testing.T) {
	t.Parallel()

	for _, code := range []int{0, 1, 2, 63, 68, 137} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			t.Parallel()

			out, op := runToExit(t, code, nil)

			if got := op.released(); len(got) != 0 || out.Released {
				t.Fatalf("releases = %+v, released %t; want none", got, out.Released)
			}
		})
	}
}

// TestCoordinatorLogsAFailedRelease proves that a release that fails joins its
// error to the returned error, wraps ErrReleaseFailed so the runner stops its
// renewal, and writes one log line with the operation and the reason.
func TestCoordinatorLogsAFailedRelease(t *testing.T) {
	t.Parallel()

	t.Run("after a refusal", func(t *testing.T) {
		t.Parallel()

		logs := newLogBuf()
		sb := newFakeSandbox(runner.IsolationGVisor)
		op := openerFor()
		op.releaseErr = errReleaseDown

		_, err := coordinatorWithLog(
			t,
			sb,
			op,
			slog.New(slog.NewTextHandler(logs, nil)),
		).Start(t.Context(), mismatchClaim())
		if !errors.Is(err, runnerproxysvc.ErrReleaseFailed) || !errors.Is(err, errReleaseDown) ||
			!errors.Is(err, runnerproxysvc.ErrStepUserRefused) {
			t.Fatalf("Start = %v, want ErrStepUserRefused, ErrReleaseFailed and the cause", err)
		}

		wantLogLine(t, logs.text())
	})

	t.Run("after a launcher exit", func(t *testing.T) {
		t.Parallel()

		logs := newLogBuf()
		out, _ := runToExit(t, 67, slog.New(slog.NewTextHandler(logs, nil)))

		if out.Released {
			t.Fatalf("Outcome = %+v, want not released", out)
		}

		wantLogLine(t, logs.text())
	})
}

// wantLogLine checks that the log holds the line of a failed release.
func wantLogLine(t *testing.T, text string) {
	t.Helper()

	for _, want := range []string{releaseMessage, "operation=plan", `reason="the release server is down"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("log = %q, want %q", text, want)
		}
	}
}

// runToExit starts a claim on gvisor whose launcher ends with code, waits for
// the phase, and returns the outcome and the opener. A logger other than nil
// makes the release fail with errReleaseDown, and the error of Wait must wrap
// ErrReleaseFailed.
func runToExit(t *testing.T, code int, logger *slog.Logger) (runnerproxysvc.Outcome, *fakeOpener) {
	t.Helper()

	sb := newFakeSandbox(runner.IsolationGVisor)
	sb.launcher = func(context.Context, runner.SandboxSpec) int { return code }

	op := openerFor()
	if logger != nil {
		op.releaseErr = errReleaseDown
	}

	claim := claimWith(newLogBuf())
	claim.Spec.Args, claim.Spec.StepUID, claim.Spec.StepGID = launcherArgs(
		"--step-uid 3000 --step-gid 3000",
	), 3000, 3000

	ph, err := coordinatorWithLog(t, sb, op, logger).Start(t.Context(), claim)
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	out, err := ph.Wait(t.Context())
	if wantFail := logger != nil; wantFail != errors.Is(err, runnerproxysvc.ErrReleaseFailed) ||
		!wantFail && err != nil {
		t.Fatalf("Wait = %v, want ErrReleaseFailed only with a failing release", err)
	}

	return out, op
}

// TestLostRecordsAreLogged checks that the coordinator logs the number of the records
// that did not get to the server: no other place shows these requests.
//
// Guard under test: the log line in stopProxy.
func TestLostRecordsAreLogged(t *testing.T) {
	t.Parallel()

	sb := newFakeSandbox(runner.IsolationGVisor)
	sb.launcher = func(ctx context.Context, spec runner.SandboxSpec) int {
		status, err := connectVia(ctx, proxyOf(t, spec), "blocked.example:443")
		if err != nil || status != http.StatusForbidden {
			t.Errorf("CONNECT = %d, %v, want 403", status, err)
		}

		return 0
	}

	op := openerFor(inspectRule(testHost, 443))
	op.opened.Records = newSender(proxy.ErrRecordsRefused)

	claim := claimWith(newLogBuf())
	claim.Spec.Args, claim.Spec.StepUID, claim.Spec.StepGID = launcherArgs(
		"--step-uid 3000 --step-gid 3000",
	), 3000, 3000

	logs := newLogBuf()

	ph, err := coordinatorWithLog(t, sb, op, slog.New(slog.NewTextHandler(logs, nil))).Start(t.Context(), claim)
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	if _, err = ph.Wait(t.Context()); !errors.Is(err, proxy.ErrRecordsLost) {
		t.Errorf("Wait = %v, want %v", err, proxy.ErrRecordsLost)
	}

	for _, want := range []string{"records of the job proxy are not complete", "operation=plan", "confirm: 1"} {
		if got := logs.text(); !strings.Contains(got, want) {
			t.Errorf("log = %q, want %q", got, want)
		}
	}
}

// holdSender fails each batch until release, then takes each batch. It keeps the end
// marks and their missing counts.
type holdSender struct {
	mu   sync.Mutex
	down bool
	ends []sentEnd
}

func (s *holdSender) SendRecords(context.Context, int, []proxyrecord.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.down {
		return net.ErrClosed
	}

	return nil
}

func (s *holdSender) EndRecords(_ context.Context, batches int, missing int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.ends = append(s.ends, sentEnd{batches: batches, missing: missing})

	return nil
}

func (s *holdSender) release() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.down = false
}

func (s *holdSender) endMarks() []sentEnd {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.ends)
}

// TestMissedServerTunnelIsLogged checks that a tunnel to the server that the job proxy
// let through with no record is marked missing, alerts the runner operator, and fails
// the close with ErrRecordsLost, also when every record in the buffer reaches the sink.
//
// Guards under test: the missing count in close, and the alert in stopProxy.
func TestMissedServerTunnelIsLogged(t *testing.T) {
	t.Parallel()

	sb := newFakeSandbox(runner.IsolationGVisor)
	sender := &holdSender{mu: sync.Mutex{}, down: true, ends: nil}

	sb.launcher = func(ctx context.Context, spec runner.SandboxSpec) int {
		p := proxyOf(t, spec)

		status, err := connectVia(ctx, p, "blocked.example:443")
		if err != nil || status != http.StatusForbidden {
			t.Errorf("CONNECT to a blocked host = %d, %v, want 403", status, err)
		}

		// The record of the blocked request fills the buffer of 2 slots. The server
		// tunnel passes with no record, and the guard refuses its dial address.
		status, err = connectVia(ctx, p, serverName+":9443")
		if err != nil || status != http.StatusForbidden {
			t.Errorf("CONNECT to the server with a full buffer = %d, %v, want 403 guard-refused", status, err)
		}

		sender.release()

		return 0
	}

	op := openerFor(inspectRule(testHost, 443))
	op.opened.Records = sender

	claim := claimWith(newLogBuf())
	claim.Spec.Args, claim.Spec.StepUID, claim.Spec.StepGID = launcherArgs(
		"--step-uid 3000 --step-gid 3000",
	), 3000, 3000

	logs := newLogBuf()

	coord := runnerproxysvc.WithRecordBufferForTests(
		coordinatorWithLog(t, sb, op, slog.New(slog.NewTextHandler(logs, nil))), 2,
	)

	ph, err := coord.Start(t.Context(), claim)
	if err != nil {
		t.Fatalf("Start = %v", err)
	}

	if _, err = ph.Wait(t.Context()); !errors.Is(err, proxy.ErrRecordsLost) {
		t.Errorf("Wait = %v, want %v", err, proxy.ErrRecordsLost)
	}

	for _, want := range []string{"records of the job proxy are not complete", "operation=plan", "confirm: 1"} {
		if got := logs.text(); !strings.Contains(got, want) {
			t.Errorf("log = %q, want %q", got, want)
		}
	}

	if ends := sender.endMarks(); len(ends) != 1 || ends[0].missing != 1 {
		t.Errorf("end marks = %+v, want one mark with 1 missing", ends)
	}
}
