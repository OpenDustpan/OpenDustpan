//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/client"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// Errors of the machine runner.
var (
	errHostGone      = errors.New("the host of the runner is gone")
	errHandoff       = errors.New("the server gave no handoff token")
	errSandboxHandle = errors.New("the sandbox handle has another type")
)

// Modes of the files of a runner.
const (
	claimDirMode = 0o700
	programMode  = 0o700
)

// noExitCode is the exit code of a claim whose launcher did not start.
const noExitCode = -1

// MachineRunnerConfig is the configuration of a MachineRunner.
type MachineRunnerConfig struct {
	// Launcher returns the command of the dustpan-launcher binary with the
	// arguments args and the environment env. The command does not run yet.
	Launcher func(args, env []string) *exec.Cmd
	// SecretsDir is a directory on a memory-backed volume. Each claim gets a
	// directory of its own in it, which goes away with the claim.
	SecretsDir string
	// CodeDir is copied to the checkout of each claim of a job that names no
	// commit. It is empty for a runner whose launcher gets the code from the
	// server.
	CodeDir string
	// CLI is the tool that the steps run.
	CLI Install
	// Join names the pool and the runner. The isolation is always process.
	Join RunnerJoin
}

// MachineRunner is a runner on this host that is made of the parts of the
// project: the poll loop of pkg/runner/client, the coordinator, and the
// launcher binary in a child process (the isolation process). The code of the
// suite is what a runner program adds to these parts: the join, the transport
// of the loop, the handler of a claim with its request for the handoff token,
// and the sandbox adapter. The suite also copies the code to the checkout and
// gives the CLI its certificate authority.
type MachineRunner struct {
	runner *FakeRunner
	cfg    MachineRunnerConfig
	tb     testing.TB
	coord  *runnerproxysvc.Coordinator
	// tools is the directory of the CLI. It is first on the PATH of the steps.
	tools string
	// work holds the work directory of each claim.
	work string

	stop context.CancelFunc
	done chan error

	mu     sync.Mutex
	gone   bool
	claims int
	live   *processHandle
	output bytes.Buffer
}

// StartMachineRunner joins a runner to the pool of cfg and starts its loop.
// The loop ends with Stop, with Kill or with the test. The end of the test
// kills a launcher that still runs, so a step that waits cannot hold the test.
func (e *Env) StartMachineRunner(ctx context.Context, tb testing.TB, cfg MachineRunnerConfig) *MachineRunner {
	tb.Helper()

	cfg.Join.Isolation = runner.IsolationProcess

	loopCtx, stop := context.WithCancel(ctx)
	m := &MachineRunner{
		runner: e.JoinFakeRunnerAs(ctx, tb, cfg.Join), cfg: cfg, tb: tb, coord: nil,
		tools: e.stepCLI(tb, cfg.CLI), work: tb.TempDir(),
		stop: stop, done: make(chan error, 1),
		mu: sync.Mutex{}, gone: false, claims: 0, live: nil, output: bytes.Buffer{},
	}
	m.coord = runnerproxysvc.NewCoordinator(&processSandbox{m: m}, m.runner.Opener(), tb.TempDir(), nil)

	loop, err := client.New(client.Config{
		Server: e.URL, Transport: machineTransport{m: m}, RunnerID: m.runner.id, Key: m.runner.priv,
		NextKey: nil, Keys: nil, Concurrency: 0, Release: launcherRelease, Lease: m.runner.lease, Wait: 0,
		BeforePoll: nil, Ticker: nil, Now: e.protocolClient().Now, Random: nil,
		Logger: slog.New(slog.NewTextHandler(m, nil)),
	})
	if err != nil {
		stop()
		tb.Fatalf("make the loop of the runner: %v", err)
	}

	go func() { m.done <- loop.Run(loopCtx, m.runClaim) }()

	tb.Cleanup(func() {
		m.Kill()

		if tb.Failed() {
			tb.Logf("runner %s:\n%s", cfg.Join.Name, m.Output())
		}
	})

	return m
}

// cliProgram is the program that starts the real CLI in a step. The arguments
// of the format are the certificate bundle, the directory of the CLI and the
// CLI, each as a word of the shell.
const cliProgram = `#!/bin/sh
export SSL_CERT_FILE=%s PATH="$PATH":%s
exec %s "$@"
`

// shellWord returns s as one quoted word of the shell.
func shellWord(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// stepCLI returns a directory with a program that has the name of the CLI and
// starts the real one with the certificate authority of the server. The launcher
// gives a step a clean environment, and a tool finds the authority in the trust
// store of its image. This host has no such store for the test.
func (e *Env) stepCLI(tb testing.TB, cli Install) string {
	tb.Helper()

	dir := tb.TempDir()
	program := filepath.Join(dir, filepath.Base(cli.Binary()))
	script := fmt.Sprintf(cliProgram, shellWord(e.CABundle()), shellWord(cli.Dir), shellWord(cli.Binary()))

	if err := os.WriteFile(program, []byte(script), programMode); err != nil {
		tb.Fatalf("write the program of the CLI: %v", err)
	}

	return dir
}

// ID returns the ID that the server gave the runner.
func (m *MachineRunner) ID() string { return m.runner.id }

// Write appends to the messages of the runner and its launchers.
func (m *MachineRunner) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	n, err := m.output.Write(p)
	if err != nil {
		return n, fmt.Errorf("keep the messages of the runner: %w", err)
	}

	return n, nil
}

// Output returns the messages of the runner and its launchers.
func (m *MachineRunner) Output() string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.output.String()
}

// Stop ends the loop of the runner, waits for it and returns its error. A
// launcher that runs gets an interrupt, and SIGKILL after the grace period. A
// second call returns the same error.
func (m *MachineRunner) Stop() error {
	m.stop()

	err := <-m.done
	m.done <- err

	return err
}

// Kill ends the runner as the loss of its host does: the loop sends no request
// any more, and the launcher and each process of its steps get SIGKILL. The
// server gets no report. A launcher that starts at the same time gets SIGKILL
// at its start.
func (m *MachineRunner) Kill() {
	m.mu.Lock()
	m.gone = true
	live := m.live
	m.mu.Unlock()

	if live != nil {
		if err := live.killTree(); err != nil {
			m.tb.Errorf("kill the launcher: %v", err)
		}
	}

	if err := m.Stop(); err != nil {
		m.tb.Logf("the loop of the runner ended with %v", err)
	}
}

// isGone reports whether Kill ran.
func (m *MachineRunner) isGone() bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.gone
}

// runClaim is the handler of the loop: it asks for the handoff token of the
// claim, starts the launcher through the coordinator and waits for its end.
func (m *MachineRunner) runClaim(ctx context.Context, w protocol.Work) error {
	code, err := m.launch(ctx, &w)

	m.mu.Lock()
	m.live = nil
	_, writeErr := fmt.Fprintf(&m.output, "the claim of the job %s ended: exit code %d, error %v\n", w.Job, code, err)
	m.mu.Unlock()

	return errors.Join(err, writeErr)
}

// launch runs the launcher of the claim w and returns its exit code.
func (m *MachineRunner) launch(ctx context.Context, w *protocol.Work) (int, error) {
	token, err := m.handoff(ctx, w.Operation)
	if err != nil {
		return noExitCode, err
	}

	work, err := m.claimDir()
	if err != nil {
		return noExitCode, err
	}

	secrets, err := os.MkdirTemp(m.cfg.SecretsDir, "claim-")
	if err != nil {
		return noExitCode, fmt.Errorf("make the secrets directory: %w", err)
	}

	code, err := m.runLauncher(ctx, w, token, work, secrets)

	return code, errors.Join(err, os.RemoveAll(secrets))
}

// runLauncher starts the launcher of the claim w through the coordinator, waits
// for its end and returns its exit code. The end of ctx stops the launcher.
func (m *MachineRunner) runLauncher(
	ctx context.Context, w *protocol.Work, token, work, secrets string,
) (int, error) {
	phase, err := m.coord.Start(ctx, &runnerproxysvc.Claim{
		Operation: w.Operation,
		Spec: runner.SandboxSpec{
			Name: runner.KubernetesJobName(w.Operation, w.Token), Image: w.Image,
			Args: launcher.Command("/dustpan/bin", &launcher.Args{
				Mode: launcher.ModeRun, Server: m.runner.env.URL, Handoff: runner.HandoffPipe,
				Coordinator: "", CAFile: "", TokenFile: "", WorkDir: work, SecretsDir: secrets, Dest: "",
				HelperArgs: nil, StepUser: nil, AllowTLS12: false, TLS12Destinations: nil,
			}),
			Env: nil, Deadline: w.Deadline.Std(), Grace: w.Grace.Std(), MemoryVolumeSize: 0, CPU: 0, Memory: 0,
			StepUID: 0, StepGID: 0,
			ProxySocket: "", // The coordinator sets the socket of the claim.
		},
		Handoff: strings.NewReader(token), Log: m,
	})
	if err != nil {
		return noExitCode, fmt.Errorf("start the claim: %w", err)
	}

	m.mu.Lock()
	live := m.live
	m.mu.Unlock()

	ended := make(chan struct{})
	defer close(ended)

	go m.stopWithClaim(ctx, live, ended, w.Grace.Std())

	out, err := phase.Wait(context.WithoutCancel(ctx))
	if err != nil {
		return out.ExitCode, fmt.Errorf("wait for the claim: %w", err)
	}

	return out.ExitCode, nil
}

// stopWithClaim stops the launcher live when ctx ends before the launcher does: the
// claim is lost or canceled, or the loop ends. The launcher gets an interrupt,
// and SIGKILL after grace.
func (m *MachineRunner) stopWithClaim(
	ctx context.Context, live *processHandle, ended <-chan struct{}, grace time.Duration,
) {
	select {
	case <-ended:
		return
	case <-ctx.Done():
	}

	err := live.Interrupt(ctx)

	timer := time.NewTimer(grace)
	defer timer.Stop()

	select {
	case <-ended:
	case <-timer.C:
		err = errors.Join(err, live.killTree())
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	fmt.Fprintf(&m.output, "the runner stopped the launcher: error %v\n", err)
}

// handoff asks for the handoff token of the claim of operation.
func (m *MachineRunner) handoff(ctx context.Context, operation string) (string, error) {
	if m.isGone() {
		return "", errHostGone
	}

	path := strings.NewReplacer("{operation}", operation).Replace(protocol.PathClaimHandoff)

	resp, err := m.runner.env.protocolClient().Signed(ctx, m.runner.priv, m.runner.id, &session.Request{
		Method: http.MethodPost, Path: path, Body: nil, Header: nil, NewConn: false,
	}, nil)
	if err != nil {
		return "", fmt.Errorf("ask for the handoff token: %w", err)
	}

	if resp.Status != http.StatusOK {
		return "", fmt.Errorf("%w: status %d", errHandoff, resp.Status)
	}

	var body protocol.HandoffResponse
	if err = json.Unmarshal(resp.Body, &body); err != nil {
		return "", fmt.Errorf("decode the handoff token: %w", err)
	}

	return body.HandoffToken, nil
}

// claimDir makes the work directory of the next claim, with the code in its
// checkout when the configuration has a code directory.
func (m *MachineRunner) claimDir() (string, error) {
	m.mu.Lock()
	m.claims++
	name := "claim-" + strconv.Itoa(m.claims)
	m.mu.Unlock()

	work := filepath.Join(m.work, name)
	if err := os.Mkdir(work, claimDirMode); err != nil {
		return "", fmt.Errorf("make the work directory: %w", err)
	}

	if m.cfg.CodeDir == "" {
		return work, nil
	}

	if err := os.CopyFS(filepath.Join(work, "checkout"), os.DirFS(m.cfg.CodeDir)); err != nil {
		return "", fmt.Errorf("copy the code: %w", err)
	}

	return work, nil
}

// machineTransport sends the requests of the loop until the host is gone.
type machineTransport struct{ m *MachineRunner }

// Do implements client.Transport.
func (t machineTransport) Do(ctx context.Context, req *session.Request) (*client.Answer, error) {
	if t.m.isGone() {
		return nil, errHostGone
	}

	resp, err := envTransport{env: t.m.runner.env}.Do(ctx, req)
	if err != nil {
		return nil, err
	}

	return &client.Answer{
		Status: resp.Status, RetryAfter: resp.RetryAfter, Body: io.NopCloser(bytes.NewReader(resp.Body)),
	}, nil
}

// processSandboxOf is the sandbox of the isolation process: the launcher runs
// as a child process of the runner. The type parameter lets Start return the
// handle type of the port with no named interface result.
type processSandboxOf[H runner.SandboxHandle] struct{ m *MachineRunner }

// processSandbox has the handle type of the port.
type processSandbox = processSandboxOf[runner.SandboxHandle]

// Isolation implements runner.Sandbox.
func (*processSandboxOf[H]) Isolation() runner.Isolation { return runner.IsolationProcess }

// Check implements runner.Sandbox.
func (*processSandboxOf[H]) Check(context.Context) error { return nil }

// Start implements runner.Sandbox. The handoff token goes to the launcher on
// the pipe of file descriptor 3.
//
// The end of the context does not kill the launcher: stopWithClaim interrupts
// it, so that the launcher stops its step and reports to the server.
func (s *processSandboxOf[H]) Start(_ context.Context, spec runner.SandboxSpec, handoff io.Reader) (H, error) {
	var none H

	cmd := s.m.cfg.Launcher(spec.Args[1:], append([]string{
		"PATH=" + s.m.tools + string(os.PathListSeparator) + os.Getenv("PATH"),
		"SSL_CERT_FILE=" + s.m.runner.env.CABundle(),
	}, spec.Env...))
	cmd.Stdout, cmd.Stderr = s.m, s.m

	if err := startWithHandoff(cmd, handoff); err != nil {
		return none, err
	}

	h := &processHandle{cmd: cmd}

	s.m.mu.Lock()
	s.m.live = h
	gone := s.m.gone
	s.m.mu.Unlock()

	if gone {
		if err := h.killTree(); err != nil {
			return none, err
		}
	}

	out, ok := any(h).(H)
	if !ok {
		return none, errSandboxHandle
	}

	return out, nil
}

// startWithHandoff starts cmd with the handoff token on file descriptor 3.
func startWithHandoff(cmd *exec.Cmd, handoff io.Reader) error {
	r, w, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("make the handoff pipe: %w", err)
	}

	_, copyErr := io.Copy(w, handoff)
	if err = errors.Join(copyErr, w.Close()); err != nil {
		return errors.Join(fmt.Errorf("write the handoff token: %w", err), r.Close())
	}

	cmd.ExtraFiles = []*os.File{r}

	if err = errors.Join(cmd.Start(), r.Close()); err != nil {
		return fmt.Errorf("start the launcher: %w", err)
	}

	return nil
}

// processHandle is the launcher process of a claim.
type processHandle struct{ cmd *exec.Cmd }

// Wait implements runner.SandboxHandle.
func (h *processHandle) Wait(context.Context) (int, error) {
	var exit *exec.ExitError
	if err := h.cmd.Wait(); err != nil && !errors.As(err, &exit) {
		return noExitCode, fmt.Errorf("wait for the launcher: %w", err)
	}

	return h.cmd.ProcessState.ExitCode(), nil
}

// Interrupt implements runner.SandboxHandle.
func (h *processHandle) Interrupt(context.Context) error {
	if err := h.cmd.Process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("interrupt the launcher: %w", err)
	}

	return nil
}

// Destroy implements runner.SandboxHandle. The handler of the claim removes the
// secrets directory after the end of the launcher.
func (h *processHandle) Destroy(context.Context) error {
	return h.killTree()
}

// killTree sends SIGKILL to the launcher, and then to each process below it. A
// step runs in a session of its own, so a signal to one group is not enough. A
// process that ended already is no error.
func (h *processHandle) killTree() error {
	pids := descendants(h.cmd.Process.Pid)

	var errs []error

	if err := h.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		errs = append(errs, fmt.Errorf("kill the launcher: %w", err))
	}

	for _, pid := range pids {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			errs = append(errs, fmt.Errorf("kill the process %d: %w", pid, err))
		}
	}

	return errors.Join(errs...)
}

// descendants returns the processes below pid. Linux lists the children of each
// thread of a process.
func descendants(pid int) []int {
	lists, err := filepath.Glob("/proc/" + strconv.Itoa(pid) + "/task/*/children")
	if err != nil {
		return nil
	}

	var out []int

	for _, list := range lists {
		raw, readErr := os.ReadFile(filepath.Clean(list))
		if readErr != nil {
			continue
		}

		for field := range strings.FieldsSeq(string(raw)) {
			if child, convErr := strconv.Atoi(field); convErr == nil {
				out = append(append(out, child), descendants(child)...)
			}
		}
	}

	return out
}
