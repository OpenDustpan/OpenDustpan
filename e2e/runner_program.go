//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner"
)

// Variables that select the dustpan-runner program. Its source is in another
// repository, so the suite cannot build it.
const (
	// EnvRunnerProgram names the variable with the absolute path of the program.
	EnvRunnerProgram = "DUSTPAN_TEST_RUNNER_BIN"
	// EnvRunnerRequired names the variable that makes a missing program a failure.
	// A CI job that must run these cases sets it, so that the job cannot pass with no
	// case. Each value that is not empty counts.
	EnvRunnerRequired = "DUSTPAN_TEST_RUNNER_REQUIRED"
)

const (
	// runnerProgramName is the name of the program in its directory.
	runnerProgramName = "dustpan-runner"
	// runnerUser is the user nobody. The program refuses to run as root.
	runnerUser = 65534
	// runnerOutputWait is the longest wait for the end of the output after the end of the
	// program. A process that the program leaves behind can hold the output open.
	runnerOutputWait = 5 * time.Second
	// runnerJoinLimit and runnerStopLimit are the longest times of a join and of the
	// end after SIGTERM. A program that hangs must fail its test and not the package.
	runnerJoinLimit = 3 * time.Minute
	runnerStopLimit = 3 * time.Minute
)

// errProgramHangs reports a program that got SIGKILL because it did not end in time.
var errProgramHangs = errors.New("the runner program did not end in time")

// RunnerProgramConfig is the configuration of a RunnerProgram.
type RunnerProgramConfig struct {
	// Program is the path of dustpan-runner, and Launcher the path of the launcher
	// of the commit under test.
	Program  string
	Launcher string
	Image    JobImage
	// Join names the pool and the runner. The isolation is always process.
	Join RunnerJoin
}

// RunnerProgram is the real dustpan-runner program in a process of its own. It
// joins with its command join and takes jobs with its command run. When the test
// runs as root, the program runs as the user nobody.
type RunnerProgram struct {
	tb  testing.TB
	id  string
	run *programRun

	mu     sync.Mutex
	output bytes.Buffer
}

// StartRunnerProgram joins the program to the pool of cfg and starts it. It ends
// with Stop, with Kill or with the test.
func (e *Env) StartRunnerProgram(ctx context.Context, tb testing.TB, cfg RunnerProgramConfig) *RunnerProgram {
	tb.Helper()

	dir, err := runnerProgramDir(cfg)
	if err != nil {
		tb.Fatalf("make the directory of the runner: %v", err)
	}

	tb.Cleanup(func() {
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			tb.Errorf("delete the directory of the runner: %v", removeErr)
		}
	})

	m := &RunnerProgram{
		tb: tb, id: "", run: nil, mu: sync.Mutex{}, output: bytes.Buffer{},
	}

	tb.Cleanup(func() {
		if tb.Failed() {
			tb.Logf("runner %s:\n%s", cfg.Join.Name, m.Output())
		}
	})

	stateDir := filepath.Join(dir, "state")
	join := m.command(dir, "join", "--server", e.URL, "--pool", cfg.Join.Pool, "--name", cfg.Join.Name,
		"--token-stdin", "--isolation", string(runner.IsolationProcess), "--network", "host",
		"--ca-file", filepath.Join(dir, "server.pem"), "--state-dir", stateDir)
	join.Stdin = strings.NewReader(e.joinToken(ctx, tb, cfg.Join) + "\n")

	for key, value := range cfg.Join.Labels {
		join.Args = append(join.Args, "--label", key+"="+value)
	}

	err = errors.Join(copyFor(e.CABundle(), filepath.Join(dir, "server.pem"), plainMode), m.join(join))
	if err != nil {
		tb.Fatalf("join the runner program: %v\n%s", err, m.Output())
	}

	m.id = e.runnerNamed(ctx, tb, cfg.Join)

	m.run, err = m.start(m.command(dir, "run", "--state-dir", stateDir, "--image", cfg.Image.Ref))
	if err != nil {
		tb.Fatalf("start the runner program: %v", err)
	}

	tb.Cleanup(m.Kill)

	return m
}

// Modes of the files that the user of the program reads.
const (
	plainMode  = 0o644
	sharedMode = 0o755
)

// runnerProgramDir makes the directory of one runner with the programs and the
// certificate of the registry. The program checks each directory above its files, so the
// directory is below the temporary directory of the host and not below the one of
// the test, which another user cannot enter.
func runnerProgramDir(cfg RunnerProgramConfig) (string, error) {
	dir, err := os.MkdirTemp("", "dustpan-runner-")
	if err != nil {
		return "", fmt.Errorf("make a directory: %w", err)
	}

	err = errors.Join(
		copyFor(cfg.Program, filepath.Join(dir, runnerProgramName), sharedMode),
		copyFor(cfg.Launcher, filepath.Join(dir, launcher.Binary), sharedMode),
		copyFor(cfg.Image.CAFile, filepath.Join(dir, "registry.pem"), plainMode),
	)

	if os.Geteuid() == 0 {
		err = errors.Join(err, os.Chown(dir, runnerUser, runnerUser))
	}

	if err != nil {
		return "", errors.Join(err, os.RemoveAll(dir))
	}

	return dir, nil
}

// copyFor copies the file from to the new file to with mode.
func copyFor(from, to string, mode os.FileMode) error {
	root, err := os.OpenRoot(filepath.Dir(to))
	if err != nil {
		return fmt.Errorf("open the directory of the copy: %w", err)
	}

	in, err := os.OpenInRoot(filepath.Dir(from), filepath.Base(from))
	if err != nil {
		return errors.Join(fmt.Errorf("open the file: %w", err), root.Close())
	}

	out, err := root.OpenFile(filepath.Base(to), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return errors.Join(fmt.Errorf("make the copy: %w", err), in.Close(), root.Close())
	}

	_, err = io.Copy(out, in)
	// The umask of the test must not take a right away.
	if err = errors.Join(err, out.Chmod(mode), out.Close(), in.Close(), root.Close()); err != nil {
		return fmt.Errorf("copy %s: %w", from, err)
	}

	return nil
}

// joinToken makes a join token of the pool of j.
func (e *Env) joinToken(ctx context.Context, tb testing.TB, j RunnerJoin) string {
	tb.Helper()

	var created struct {
		Token string `json:"token"`
	}

	e.apiCreated(ctx, tb, http.MethodPost,
		"/api/dustpan/v1/namespaces/"+j.Namespace+"/runner-pools/"+j.Pool+"/join-tokens", &created)

	return created.Token
}

// poolRunner is the part of a runner in the list of its pool that the suite reads.
type poolRunner struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// runnerNamed returns the ID of the runner with the name of j.
func (e *Env) runnerNamed(ctx context.Context, tb testing.TB, j RunnerJoin) string {
	tb.Helper()

	status, body, err := e.APIStatus(ctx, http.MethodGet,
		"/api/dustpan/v1/namespaces/"+j.Namespace+"/runner-pools/"+j.Pool+"/runners", "")
	if err != nil || status != http.StatusOK {
		tb.Fatalf("list the runners = %d, %v: %s", status, err, body)
	}

	var list struct {
		Runners []poolRunner `json:"runners"`
	}
	if err = json.Unmarshal([]byte(body), &list); err != nil {
		tb.Fatalf("decode the runners: %v", err)
	}

	for _, r := range list.Runners {
		if r.Name == j.Name {
			return r.ID
		}
	}

	tb.Fatalf("the runner %s is not in the pool: %s", j.Name, body)

	return ""
}

// ID returns the ID that the server gave the runner.
func (m *RunnerProgram) ID() string { return m.id }

// Write appends to the messages of the program.
func (m *RunnerProgram) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	n, err := m.output.Write(p)
	if err != nil {
		return n, fmt.Errorf("keep the messages of the runner: %w", err)
	}

	return n, nil
}

// Output returns the messages of the program.
func (m *RunnerProgram) Output() string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.output.String()
}

// Wait checks that the program exits on its own after a drain. It sends
// SIGKILL and returns an error if the program does not exit in time.
func (m *RunnerProgram) Wait() error {
	return m.run.wait(runnerStopLimit)
}

// Stop sends SIGTERM to the program, waits for its end and returns its error. The
// program ends its job first. A program that does not end in time gets SIGKILL.
func (m *RunnerProgram) Stop() error {
	if err := m.run.signal(syscall.SIGTERM); err != nil {
		return err
	}

	return m.run.wait(runnerStopLimit)
}

// Kill sends SIGKILL to the program only, and waits for its end. The program must
// leave no process of its job behind.
func (m *RunnerProgram) Kill() {
	if err := m.run.signal(syscall.SIGKILL); err != nil {
		m.tb.Errorf("kill the runner program: %v", err)
	}

	<-m.run.done
}

// programRun is one process of the program.
type programRun struct {
	cmd  *exec.Cmd
	done chan struct{}
	// err is the error of the process. It is ready when done is closed.
	err error
}

// signal sends sig to the process. The end of the process before is not an error.
func (r *programRun) signal(sig syscall.Signal) error {
	if err := r.cmd.Process.Signal(sig); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("send the signal %v to the runner program: %w", sig, err)
	}

	return nil
}

// wait waits for the end of the process and returns its error. After limit, it sends
// SIGKILL and returns errProgramHangs.
func (r *programRun) wait(limit time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()

	select {
	case <-r.done:
		return r.err
	case <-ctx.Done():
	}

	err := r.signal(syscall.SIGKILL)
	<-r.done

	return errors.Join(fmt.Errorf("%w: %v", errProgramHangs, limit), err)
}

// start starts cmd. The messages of the program get a line for its end.
func (m *RunnerProgram) start(cmd *exec.Cmd) (*programRun, error) {
	r := &programRun{cmd: cmd, done: make(chan struct{}), err: nil}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", cmd.Args[1], err)
	}

	go func() {
		defer close(r.done)

		r.err = cmd.Wait()
		if _, err := fmt.Fprintf(m, "the command %s ended: %v\n", cmd.Args[1], cmd.ProcessState); err != nil {
			r.err = errors.Join(r.err, err)
		}
	}()

	return r, nil
}

// join runs the command cmd to its end.
func (m *RunnerProgram) join(cmd *exec.Cmd) error {
	r, err := m.start(cmd)
	if err != nil {
		return err
	}

	return r.wait(runnerJoinLimit)
}

// command returns a command of the program. It gets no variable of the test, and it
// does not end with the context of the test: Stop and Kill say how it ends.
func (m *RunnerProgram) command(dir string, args ...string) *exec.Cmd {
	cmd := new(exec.Cmd)
	cmd.Path = filepath.Join(dir, runnerProgramName)
	cmd.Args = append([]string{runnerProgramName}, args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=/usr/bin:/bin", "HOME=" + dir, "TMPDIR=" + dir, "SSL_CERT_FILE=" + filepath.Join(dir, "registry.pem"),
	}
	cmd.Stdout, cmd.Stderr = m, m
	cmd.WaitDelay = runnerOutputWait

	if os.Geteuid() == 0 {
		attr := new(syscall.SysProcAttr)
		attr.Credential = &syscall.Credential{Uid: runnerUser, Gid: runnerUser, Groups: nil, NoSetGroups: false}
		cmd.SysProcAttr = attr
	}

	return cmd
}
