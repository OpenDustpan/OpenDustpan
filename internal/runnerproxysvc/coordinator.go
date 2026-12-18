package runnerproxysvc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/internal/runnerroute"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// ErrStepUserRefused is the error for a claim whose step user is not valid for
// the isolation, or differs between the spec and the command line of the
// launcher. No proxy session opens and no sandbox starts.
var ErrStepUserRefused = errors.New("the step user of the claim is refused")

// ErrClaimFailed is the error for a claim that ends failed before any step
// starts, because its job proxy did not start. The sandbox of the claim is not
// started.
var ErrClaimFailed = errors.New("the claim failed before any step started")

// The fixed reasons of the coordinator. Each one is written to the job log as
// a blocked line, and no text of a library error goes with it.
const (
	// ReasonStartFailed: the job proxy did not start, or the sandbox did not.
	ReasonStartFailed proxy.Reason = "start-failed"
	// ReasonProxyLost: the job proxy stopped before the sandbox ended.
	ReasonProxyLost proxy.Reason = "proxy-lost"
	// ReasonUnavailable: the proxy session open failed for a reason that is
	// not one of the codes of the protocol.
	ReasonUnavailable proxy.Reason = "unavailable"
)

// openReasons are the codes of a refusal of the proxy session open that the
// coordinator writes as they are. Another code is written as ReasonUnavailable.
func openReasons() []string {
	return []string{
		protocol.ErrorRulesNotRenderable, protocol.ErrorClaimLost, protocol.ErrorBadProof,
		protocol.ErrorWrongSessionKind,
	}
}

// OpenError is the refusal of the proxy session open by the server. Code is
// the code of the protocol error (for example "rules-not-renderable").
type OpenError struct {
	Code string
}

// Error returns a fixed text with the code.
func (e *OpenError) Error() string {
	return "the proxy session open was refused: " + e.reason()
}

// reason returns the code when it is a known one, and ReasonUnavailable
// otherwise, so that no text from outside reaches the job log.
func (e *OpenError) reason() string {
	if slices.Contains(openReasons(), e.Code) {
		return e.Code
	}

	return string(ReasonUnavailable)
}

// Opened is the answer of the proxy session open: the assignment of the claim
// and the credential of the upstream proxy of the pool, or nil.
type Opened struct {
	Assignment protocol.ProxyAssignment
	Upstream   *protocol.UpstreamCredentialResponse
}

// Opener opens the proxy session of a claim over the runner protocol (the
// proxy handoff and the proxy session paths under /runner/v1, with the runner
// key credential), and reads the assignment. It returns an *OpenError for a
// refusal of the server. A failure of the transport is another error.
type Opener interface {
	Open(ctx context.Context, operation string) (Opened, error)
}

// Claim is one claimed phase that the coordinator starts.
type Claim struct {
	// Operation is the operation of the job: plan, apply, destroy or refresh.
	Operation string
	// Spec is the sandbox spec of the claim. The coordinator never changes it
	// for a unit with no proxy rules.
	Spec runner.SandboxSpec
	// Handoff is the handoff token of the launcher.
	Handoff io.Reader
	// Log is the job log. It is required.
	Log io.Writer
}

// Coordinator starts the job proxy of a claim, then the sandbox. It builds
// on the runner.Sandbox port: it does not set a route, and it does not drop a
// packet. The sandbox adapter does, from the Plan of the claim.
type Coordinator struct {
	sandbox  runner.Sandbox
	opener   Opener
	hostAddr netip.Addr
	resolver proxy.Resolver

	// loopbackForTests lets the loopback addresses pass the outbound guard.
	// Only the tests set it.
	loopbackForTests bool
}

// NewCoordinator returns a Coordinator for the sandbox. hostAddr is the
// address of the host on the network of the sandbox, for the isolation kinds
// that run the job proxy on the host. A nil resolver means the system
// resolver.
func NewCoordinator(sb runner.Sandbox, op Opener, hostAddr netip.Addr, res proxy.Resolver) *Coordinator {
	return &Coordinator{sandbox: sb, opener: op, hostAddr: hostAddr, resolver: res, loopbackForTests: false}
}

// Start starts the claim. It opens the proxy session first. When the unit has
// no proxy rules, it starts the sandbox with the spec as it is, and no job
// proxy. Otherwise it starts the job proxy, and then the sandbox with the
// address of the proxy in the environment. Each failure before the sandbox
// starts gives an error that wraps ErrClaimFailed and writes one blocked line
// with a fixed reason, and no sandbox starts.
func (c *Coordinator) Start(ctx context.Context, claim *Claim) (*Phase, error) {
	if claim.Log == nil {
		return nil, fmt.Errorf("%w: %w", ErrClaimFailed, ErrNoLog)
	}

	log := &lockedWriter{mu: sync.Mutex{}, w: claim.Log}

	// Defense in depth: the sandbox adapter and the launcher check the step
	// user again; these checks stay so that no proxy session opens and no
	// sandbox starts from a spec whose step user is not valid, or whose
	// command line names another step user. They do not rely on the adapter.
	iso := c.sandbox.Isolation()
	if err := runner.CheckStepUser(iso, claim.Spec.StepUID, claim.Spec.StepGID); err != nil {
		return nil, failStart(log, ReasonStartFailed, errors.Join(ErrStepUserRefused, err))
	}

	if err := launcher.CheckSandboxSpec(iso, &claim.Spec); err != nil {
		return nil, failStart(log, ReasonStartFailed, errors.Join(ErrStepUserRefused, err))
	}

	opened, err := c.opener.Open(ctx, claim.Operation)
	if err != nil {
		// The proxy gets no rules: nothing starts from a refused open.
		return nil, failStart(log, openReason(err), err)
	}

	plan, err := PlanStart(&opened.Assignment, Isolation(c.sandbox.Isolation()), c.hostAddr)
	if err != nil {
		return nil, failStart(log, ReasonStartFailed, err)
	}

	// A unit with proxy rules never runs on the process isolation: the drop
	// of the other packets needs a kernel boundary that the process
	// isolation has not.
	if plan.Proxy {
		// Defense in depth: PlanStart gives the process isolation a plan
		// today; this check stays so that a claim on that isolation never
		// starts a job proxy or a sandbox, whatever a later change of the
		// plan does. It does not rely on PlanStart or on the sandbox adapter.
		if refuseErr := runnerroute.Refuse(c.sandbox.Isolation(), opened.Assignment.Unit); refuseErr != nil {
			return nil, failStart(log, ReasonStartFailed, refuseErr)
		}
	}

	ph := newPhase(log)

	if !plan.Proxy {
		if serr := c.startSandbox(ctx, claim, &claim.Spec, ph); serr != nil {
			return nil, serr
		}

		return ph, nil
	}

	sp, err := c.startProxy(ctx, &opened, &plan, log)
	if err != nil {
		return nil, failStart(log, ReasonStartFailed, err)
	}

	ph.proxy = sp.srv
	ph.listener = sp.ln

	// The job proxy serves before the sandbox starts, so that no step runs
	// while the proxy is not ready.
	ph.serve(sp.credential)

	spec := claim.Spec
	spec.Env = append(slices.Clone(spec.Env), proxyEnv(sp.ln.Addr().String(), sp.credential)...)

	if err = c.startSandbox(ctx, claim, &spec, ph); err != nil {
		return nil, errors.Join(err, ph.stopProxy())
	}

	return ph, nil
}

// newPhase returns a Phase with no sandbox and no job proxy.
func newPhase(log io.Writer) *Phase {
	return &Phase{
		handle: nil, log: log, proxy: nil, listener: nil, lost: make(chan struct{}),
		closing: atomic.Bool{}, done: make(chan struct{}), serveErrors: atomic.Int64{},
	}
}

// startedProxy is a job proxy that is built and bound, and not yet serving.
type startedProxy struct {
	srv        *Server
	ln         net.Listener
	credential string
}

// startProxy builds the job proxy and binds its listener on the address of
// the plan. It makes the session credential of the claim.
func (c *Coordinator) startProxy(ctx context.Context, opened *Opened, plan *Plan, log io.Writer) (startedProxy, error) {
	none := startedProxy{srv: nil, ln: nil, credential: ""}
	cfg := &Config{
		// The coordinator takes no TLS setting, so its job proxy uses the
		// zero policy: TLS 1.3 for each upstream, with no exception. A caller
		// that needs TLS 1.2 runs the proxy process with its TLS flags.
		TLS:        tlspolicy.Policy{},
		Assignment: opened.Assignment, Upstream: opened.Upstream, Log: log, Resolver: c.resolver,
		loopbackForTests: c.loopbackForTests,
	}

	srv, err := New(cfg)
	if err != nil {
		return none, err
	}

	cred, err := newCredential()
	if err != nil {
		return none, errors.Join(err, srv.Close())
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "tcp", plan.Listen.String())
	if err != nil {
		return none, errors.Join(fmt.Errorf("listen for the job proxy: %w", err), srv.Close())
	}

	return startedProxy{srv: srv, ln: ln, credential: cred}, nil
}

// startSandbox starts the sandbox with spec and sets its handle in ph.
func (c *Coordinator) startSandbox(ctx context.Context, claim *Claim, spec *runner.SandboxSpec, ph *Phase) error {
	h, err := c.sandbox.Start(ctx, *spec, claim.Handoff)
	if err != nil {
		return failStart(ph.log, ReasonStartFailed, err)
	}

	ph.handle = h

	return nil
}

// failStart writes the blocked line with the fixed reason and returns the
// error of the failed claim. The text of cause stays in the returned error and
// never reaches the job log.
func failStart(log io.Writer, reason proxy.Reason, cause error) error {
	// A job log that does not take the line is part of the failure.
	return errors.Join(fmt.Errorf("%w: %w", ErrClaimFailed, cause), writeReason(log, reason))
}

// writeReason writes the blocked line of the coordinator with the fixed reason.
func writeReason(log io.Writer, reason proxy.Reason) error {
	bl, err := NewBlockedLog(log)
	if err != nil {
		return err
	}

	return bl.Write(proxy.Record{
		Job: "", Phase: "", Unit: "", Operation: "", Mode: "", Method: "", Host: "", Path: "",
		RuleID: "", Allowed: false, Reason: reason, Status: 0, Bytes: 0, Time: time.Time{},
	})
}

// openReason returns the fixed reason for the error of the proxy session open.
func openReason(err error) proxy.Reason {
	if oe, ok := errors.AsType[*OpenError](err); ok {
		return proxy.Reason(oe.reason())
	}

	return ReasonUnavailable
}

// newCredential returns the session credential of a claim: 32 random bytes.
func newCredential() (string, error) {
	var b [32]byte

	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("make the session credential: %w", err)
	}

	return hex.EncodeToString(b[:]), nil
}

// proxyEnv returns the environment variables that give a step the address of
// the job proxy and the session credential of its claim.
func proxyEnv(addr, credential string) []string {
	u := url.URL{Scheme: "http", User: url.UserPassword(SessionUser, credential), Host: addr}
	v := u.String()

	return []string{"HTTP_PROXY=" + v, "HTTPS_PROXY=" + v, "http_proxy=" + v, "https_proxy=" + v}
}

// closeProxy closes the job proxy and its listener, and returns the errors of
// the closes. A listener that the serve loop closed already is not an error.
func closeProxy(srv *Server, ln net.Listener) error {
	var errs []error

	if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		errs = append(errs, fmt.Errorf("close the listener of the job proxy: %w", err))
	}

	if err := srv.Close(); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

// lockedWriter makes the writes of the job proxy and of the coordinator to the
// job log safe for use from many goroutines.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	n, err := l.w.Write(p)
	if err != nil {
		return n, fmt.Errorf("write the job log: %w", err)
	}

	return n, nil
}

// Outcome is the end of a phase.
type Outcome struct {
	// ExitCode is the exit code of the launcher. It is -1 when the phase ended
	// because the job proxy was lost.
	ExitCode int
	// Failed is true when the phase failed: a launcher exit that is not zero,
	// or the loss of the job proxy.
	Failed bool
	// Reason is ReasonProxyLost when the job proxy stopped, and empty
	// otherwise.
	Reason proxy.Reason
}

// Phase is one started claim.
type Phase struct {
	handle   runner.SandboxHandle
	log      io.Writer
	proxy    *Server
	listener net.Listener

	// lost closes when the job proxy stops before the sandbox ends.
	lost    chan struct{}
	closing atomic.Bool
	done    chan struct{}
	// serveErrors counts the stops of the job proxy with an error, and the
	// closes of its listener that failed.
	serveErrors atomic.Int64
}

// waitResult is the end of the launcher of a sandbox.
type waitResult struct {
	code int
	err  error
}

// Proxied reports whether the phase has a job proxy.
func (p *Phase) Proxied() bool { return p.proxy != nil }

// Wait waits for the end of the phase. When the job proxy stops before the
// sandbox ends, the sandbox is destroyed at once, the job log gets one blocked
// line with the reason proxy-lost, and the phase ends failed: a step never
// keeps running with no proxy, and nothing falls back to a direct route.
func (p *Phase) Wait(ctx context.Context) (Outcome, error) {
	exit := make(chan waitResult, 1)

	go func() {
		code, err := p.handle.Wait(ctx)
		exit <- waitResult{code: code, err: err}
	}()

	var lost <-chan struct{}
	if p.proxy != nil {
		lost = p.lost
	}

	select {
	case r := <-exit:
		stopErr := p.stopProxy()

		if r.err != nil {
			out := Outcome{ExitCode: -1, Failed: true, Reason: ""}

			return out, errors.Join(fmt.Errorf("wait for the sandbox: %w", r.err), stopErr)
		}

		return Outcome{ExitCode: r.code, Failed: r.code != 0, Reason: ""}, stopErr
	case <-lost:
		return p.loseProxy(ctx, exit)
	}
}

// serve runs the job proxy until it stops. A stop that the coordinator did not
// ask for closes lost.
func (p *Phase) serve(credential string) {
	go func() {
		defer close(p.done)

		if err := p.proxy.Serve(p.listener, credential); err != nil {
			p.serveErrors.Add(1)
		}

		// Fail closed: a proxy that stopped must not leave a listener that
		// takes connections and never answers.
		if err := p.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			p.serveErrors.Add(1)
		}

		if !p.closing.Load() {
			close(p.lost)
		}
	}()
}

// stopProxy stops the job proxy on purpose, after the sandbox ended.
func (p *Phase) stopProxy() error {
	if p.proxy == nil {
		return nil
	}

	p.closing.Store(true)

	err := closeProxy(p.proxy, p.listener)

	<-p.done

	return err
}

// loseProxy ends the sandbox after the loss of the job proxy.
func (p *Phase) loseProxy(ctx context.Context, exit <-chan waitResult) (Outcome, error) {
	logErr := writeReason(p.log, ReasonProxyLost)

	// The sandbox ends with SIGKILL: a step must not run on with no proxy.
	destroyErr := p.handle.Destroy(context.WithoutCancel(ctx))

	<-exit

	stopErr := p.stopProxy()

	out := Outcome{ExitCode: -1, Failed: true, Reason: ReasonProxyLost}

	if destroyErr != nil {
		destroyErr = fmt.Errorf("destroy the sandbox: %w", destroyErr)
	}

	return out, errors.Join(logErr, destroyErr, stopErr)
}
