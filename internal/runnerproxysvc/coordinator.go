package runnerproxysvc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/pkg/jobproxy/proxyrecord"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/runner/runneronly/sandboxroute"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// ErrStepUserRefused is the error for a claim whose step user is not valid for
// the isolation, or differs between the spec and the command line of the
// launcher. No proxy session opens and no sandbox starts.
var ErrStepUserRefused = errors.New("the step user of the claim is refused")

// ErrReleaseFailed is the error for a refused or ended claim that the server
// did not release. The claim then ends when its lease expires, and the next
// poll takes the operation over. The runner that renews the claim stops its
// renewal when an error wraps ErrReleaseFailed: a renewal would keep a claim
// that no launcher runs.
var ErrReleaseFailed = errors.New("the release of the claim failed")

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
		protocol.ErrorWrongSessionKind, protocol.ErrorIsolationRefused,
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

// Opened is the answer of the proxy session open: the assignment of the claim,
// the credential of the upstream proxy of the pool, or nil, and the sender of the
// records of the session.
type Opened struct {
	Assignment protocol.ProxyAssignment
	Upstream   *protocol.UpstreamCredentialResponse
	Records    RecordSender
}

// Opener opens the proxy session of a claim over the runner protocol (the
// proxy handoff and the proxy session paths under /runner/v1, with the runner
// key credential), and reads the assignment. It returns an *OpenError for a
// refusal of the server. A failure of the transport is another error.
type Opener interface {
	Open(ctx context.Context, operation string) (Opened, error)
	// Release gives the claim of operation back to the server with the reason
	// and, for the reason launcher-exit, the exit code of the launcher. It
	// returns an error for a refusal of the server or a call that got no
	// answer.
	Release(ctx context.Context, operation string, r protocol.ReleaseRequest) error
}

// Claim is one claimed phase that the coordinator starts.
type Claim struct {
	// Operation is the ID of the operation of the job. For a claim with proxy
	// rules on firecracker or gvisor it is a part of the path of the proxy
	// socket, so it may hold only letters, digits, "-" and "_".
	Operation string
	// Spec is the sandbox spec of the claim. The coordinator never changes it
	// for a unit with no proxy rules.
	Spec runner.SandboxSpec
	// Handoff is the handoff token of the launcher.
	Handoff io.Reader
	// Log is the job log. It is required.
	Log io.Writer
}

// Coordinator starts the job proxy of a claim, then the sandbox. It builds on
// the runner.Sandbox port. On firecracker and gvisor the job proxy listens on
// a Unix socket of the claim, and SandboxSpec.ProxySocket gives its path to the
// sandbox adapter. The adapter gives the sandbox no network and only that
// socket, and starts the forwarder of the launcher in it.
type Coordinator struct {
	sandbox   runner.Sandbox
	opener    Opener
	socketDir string
	resolver  proxy.Resolver

	// log gets the line of a release that failed. It is never nil.
	log *slog.Logger
	// loopbackForTests lets the loopback addresses pass the outbound guard.
	// Only the tests set it.
	loopbackForTests bool
	// recordBufferForTests is the size of the record buffer of the job proxy.
	// Zero keeps the default. Only the tests set it.
	recordBufferForTests int
}

// NewCoordinator returns a Coordinator for the sandbox. socketDir is the
// directory of the proxy sockets, for the isolation kinds that run the job
// proxy on the host. It must exist, and only its owner may write to it. The
// coordinator makes one directory in it for each claim, and removes it when
// the job proxy stops. A claim with proxy rules fails when socketDir is not
// valid. A nil resolver means the system resolver.
func NewCoordinator(sb runner.Sandbox, op Opener, socketDir string, res proxy.Resolver) *Coordinator {
	return &Coordinator{
		sandbox: sb, opener: op, socketDir: socketDir, resolver: res, log: slog.Default(), loopbackForTests: false,
		recordBufferForTests: 0,
	}
}

// WithLogger sets the logger of the coordinator and returns it. A nil logger
// keeps the current one. The coordinator logs one line when the release of a
// claim fails.
func (c *Coordinator) WithLogger(l *slog.Logger) *Coordinator {
	if l != nil {
		c.log = l
	}

	return c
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

	iso := c.sandbox.Isolation()
	if err := c.checkClaim(ctx, claim, iso, log); err != nil {
		return nil, err
	}

	opened, err := c.opener.Open(ctx, claim.Operation)
	if err != nil {
		// The proxy gets no rules: nothing starts from a refused open.
		return nil, failStart(log, openReason(err), err)
	}

	plan, err := PlanStart(&opened.Assignment, Isolation(iso))
	if err != nil {
		return nil, failStart(log, ReasonStartFailed, err)
	}

	// A unit with proxy rules never runs on the process isolation: a sandbox
	// with no network needs a kernel boundary that the process isolation has
	// not.
	if plan.Proxy {
		// Defense in depth: PlanStart gives the process isolation a plan
		// today; this check stays so that a claim on that isolation never
		// starts a job proxy or a sandbox, whatever a later change of the
		// plan does. It does not rely on PlanStart or on the sandbox adapter.
		if refuseErr := sandboxroute.Refuse(iso, opened.Assignment.Unit); refuseErr != nil {
			return nil, failStart(log, ReasonStartFailed, refuseErr)
		}
	}

	ph := c.newPhase(log, claim.Operation)

	if !plan.Proxy {
		if serr := c.startSandbox(ctx, claim, &claim.Spec, ph); serr != nil {
			return nil, serr
		}

		return ph, nil
	}

	sp, err := c.startProxy(ctx, &opened, &plan, claim.Operation, log)
	if err != nil {
		return nil, failStart(log, ReasonStartFailed, err)
	}

	ph.proxy = sp.srv
	ph.listener = sp.ln

	// The job proxy serves before the sandbox starts, so that no step runs
	// while the proxy is not ready.
	ph.serve(sp.credential)

	spec := claim.Spec
	spec.Env = append(slices.Clone(spec.Env), proxyEnv(sp.stepAddr, sp.credential)...)
	spec.ProxySocket = sp.socket

	if err = c.startSandbox(ctx, claim, &spec, ph); err != nil {
		return nil, errors.Join(err, ph.stopProxy(ctx))
	}

	return ph, nil
}

// checkClaim checks the spec of claim before the proxy session opens. It ends
// the claim when it refuses the spec.
func (c *Coordinator) checkClaim(ctx context.Context, claim *Claim, iso runner.Isolation, log io.Writer) error {
	// Defense in depth: the sandbox adapter and the launcher check the step
	// user again; these checks stay so that no proxy session opens and no
	// sandbox starts from a spec whose step user is not valid, or whose
	// command line names another step user. They do not rely on the adapter.
	if err := runner.CheckStepUser(iso, claim.Spec.StepUID, claim.Spec.StepGID); err != nil {
		return c.refuseStepUser(ctx, log, claim.Operation, err)
	}

	if err := launcher.CheckSandboxSpec(iso, &claim.Spec); err != nil {
		return c.refuseStepUser(ctx, log, claim.Operation, err)
	}

	// Defense in depth: the field is for the coordinator only. This check stays
	// so that a caller cannot make the sandbox adapter mount another socket of
	// the host. It does not rely on the caller or on the adapter.
	if claim.Spec.ProxySocket != "" {
		return failStart(log, ReasonStartFailed, ErrSpecSocket)
	}

	return nil
}

// msgReleaseFailed is the log message of a release that failed.
const msgReleaseFailed = "the release of the claim failed, and the claim ends when its lease expires"

// msgRecordsLost is the log message of records that did not get to the server.
const msgRecordsLost = "the records of the job proxy are not complete"

// releaseTimeout bounds the release of a claim. The release does not stop when
// the context of the caller ends, so a canceled caller does not leave a claim
// that no launcher runs.
const releaseTimeout = 30 * time.Second

// refuseStepUser ends a claim whose step user was refused: the blocked line
// with the reason start-failed, and the release of the claim with the reason
// step-user-refused. The returned error wraps ErrClaimFailed and
// ErrStepUserRefused, and also ErrReleaseFailed when the release failed.
func (c *Coordinator) refuseStepUser(ctx context.Context, log io.Writer, operation string, cause error) error {
	startErr := failStart(log, ReasonStartFailed, errors.Join(ErrStepUserRefused, cause))

	relErr := c.release(ctx, operation, &protocol.ReleaseRequest{
		Reason: protocol.ReleaseReasonStepUserRefused, ExitCode: nil, Refusal: "",
	})

	return errors.Join(startErr, relErr)
}

// release gives the claim of operation back. On an error it logs the line that
// tells the person that the claim ends when its lease expires, and returns an
// error that wraps ErrReleaseFailed.
func (c *Coordinator) release(ctx context.Context, operation string, r *protocol.ReleaseRequest) error {
	return releaseClaim(ctx, c.opener, c.log, operation, r)
}

// releaseClaim is the release of Coordinator.release and Phase.Wait.
func releaseClaim(
	ctx context.Context, op Opener, logger *slog.Logger, operation string, r *protocol.ReleaseRequest,
) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()

	err := op.Release(ctx, operation, *r)
	if err == nil {
		return nil
	}

	// The operation and the reason are attributes, so a handler of the log
	// quotes a line break and no value can start a second line.
	logger.ErrorContext(ctx, msgReleaseFailed, slog.String("operation", operation), slog.String("reason", err.Error()))

	return fmt.Errorf("%w: %w", ErrReleaseFailed, err)
}

// newPhase returns a Phase with no sandbox and no job proxy. It releases the
// claim of operation through c when the launcher ends with an exit code that
// asks for a release.
func (c *Coordinator) newPhase(log io.Writer, operation string) *Phase {
	return &Phase{
		handle: nil, log: log, proxy: nil, listener: nil, lost: make(chan struct{}),
		closing: atomic.Bool{}, done: make(chan struct{}), serveErrors: atomic.Int64{},
		operation: operation, opener: c.opener, logger: c.log,
	}
}

// startedProxy is a job proxy that is built and bound, and not yet serving.
type startedProxy struct {
	srv        *Server
	ln         net.Listener
	credential string
	// stepAddr is the address of the proxy for the steps: the address of the
	// forwarder in the sandbox, or the address of the job proxy itself.
	stepAddr string
	// socket is the path of the socket of the claim on the host, or empty for
	// a job proxy that runs in the place of the claim.
	socket string
}

// startProxy builds the job proxy and binds its listener: a new socket of the
// claim, or the loopback address of the plan. It makes the session credential
// of the claim.
func (c *Coordinator) startProxy(
	ctx context.Context, opened *Opened, plan *Plan, operation string, log io.Writer,
) (startedProxy, error) {
	none := startedProxy{srv: nil, ln: nil, credential: "", stepAddr: "", socket: ""}
	cfg := &Config{
		// The coordinator takes no TLS setting, so its job proxy uses the
		// zero policy: TLS 1.3 for each upstream, with no exception. A caller
		// that needs TLS 1.2 runs the proxy process with its TLS flags.
		TLS:              tlspolicy.Policy{},
		Assignment:       opened.Assignment,
		Upstream:         opened.Upstream,
		Records:          opened.Records,
		Log:              log,
		Resolver:         c.resolver,
		loopbackForTests: c.loopbackForTests,
		recordBuffer:     c.recordBufferForTests,
	}

	srv, err := New(cfg)
	if err != nil {
		return none, err
	}

	cred, err := newCredential()
	if err != nil {
		return none, errors.Join(err, srv.Close())
	}

	if plan.OnHost {
		sock, serr := listenForClaim(ctx, c.socketDir, operation)
		if serr != nil {
			return none, errors.Join(fmt.Errorf("listen for the job proxy: %w", serr), srv.Close())
		}

		return startedProxy{
			srv: srv, ln: sock, credential: cred, stepAddr: sandboxroute.ForwarderAddr, socket: sock.path(),
		}, nil
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "tcp", plan.Listen.String())
	if err != nil {
		return none, errors.Join(fmt.Errorf("listen for the job proxy: %w", err), srv.Close())
	}

	return startedProxy{srv: srv, ln: ln, credential: cred, stepAddr: ln.Addr().String(), socket: ""}, nil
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

	return bl.Write(coordinatorRecord(reason))
}

// coordinatorRecord returns a record that is of no request and has only the
// reason.
func coordinatorRecord(reason proxy.Reason) proxy.Record {
	return proxy.Record{
		ID: 0, Part: proxyrecord.PartRefused, Job: "", Phase: "", Unit: "", Operation: "", Mode: "", Method: "",
		Host: "", Path: "", RuleID: "", Allowed: false, Reason: reason, Status: 0, Bytes: 0, Time: time.Time{},
	}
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
// its proxy and the session credential of its claim.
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
	// Released is true when the coordinator gave the claim back to the server
	// because the launcher ended with an exit code that asks for a release.
	Released bool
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

	// operation, opener and logger release the claim after a launcher exit
	// that asks for it.
	operation string
	opener    Opener
	logger    *slog.Logger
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
		stopErr := p.stopProxy(ctx)

		if r.err != nil {
			out := Outcome{ExitCode: -1, Failed: true, Reason: "", Released: false}

			return out, errors.Join(fmt.Errorf("wait for the sandbox: %w", r.err), stopErr)
		}

		out := Outcome{ExitCode: r.code, Failed: r.code != 0, Reason: "", Released: false}

		return p.releaseAfterExit(ctx, out, stopErr)
	case <-lost:
		return p.loseProxy(ctx, exit)
	}
}

// releaseAfterExit releases the claim when the exit code of the launcher has
// the disposition release: no step began, so the server can give the phase to
// another runner. Any other exit code leaves the claim to the server.
//
// Defense in depth: the server checks the exit code of a release with an
// allowlist too. This check stays so that the coordinator never sends an exit
// code that asks for no release.
func (p *Phase) releaseAfterExit(ctx context.Context, out Outcome, stopErr error) (Outcome, error) {
	if launcher.DispositionFor(launcher.ExitCode(out.ExitCode)) != launcher.DispositionRelease {
		return out, stopErr
	}

	code := out.ExitCode
	err := releaseClaim(ctx, p.opener, p.logger, p.operation, &protocol.ReleaseRequest{
		Reason: protocol.ReleaseReasonLauncherExit, ExitCode: &code, Refusal: "",
	})
	out.Released = err == nil

	return out, errors.Join(stopErr, err)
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
// The records show each request of the steps, so it logs the records that did not get to
// the server, with their number.
func (p *Phase) stopProxy(ctx context.Context) error {
	if p.proxy == nil {
		return nil
	}

	p.closing.Store(true)

	err := closeProxy(p.proxy, p.listener)

	<-p.done

	if errors.Is(err, proxy.ErrRecordsLost) {
		p.logger.ErrorContext(
			ctx, msgRecordsLost, slog.String("operation", p.operation), slog.String("reason", err.Error()),
		)
	}

	return err
}

// loseProxy ends the sandbox after the loss of the job proxy.
func (p *Phase) loseProxy(ctx context.Context, exit <-chan waitResult) (Outcome, error) {
	logErr := writeReason(p.log, ReasonProxyLost)

	// The sandbox ends with SIGKILL: a step must not run on with no proxy.
	destroyErr := p.handle.Destroy(context.WithoutCancel(ctx))

	<-exit

	stopErr := p.stopProxy(ctx)

	out := Outcome{ExitCode: -1, Failed: true, Reason: ReasonProxyLost, Released: false}

	if destroyErr != nil {
		destroyErr = fmt.Errorf("destroy the sandbox: %w", destroyErr)
	}

	return out, errors.Join(logErr, destroyErr, stopErr)
}
