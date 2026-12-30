//go:build e2e

package e2e_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

var errLauncherRun = errors.New("the phase that the launcher ran is not as expected")

// launcherLimit is the longest run of the launcher binary in the suite.
const launcherLimit = 2 * time.Minute

// memoryDir is the memory-backed volume of the secrets directory.
const memoryDir = "/dev/shm"

// subreaperNote is the first line of the log of each step. The launcher of
// the suite is not process 1, so it selects the mode subreaper.
const subreaperNote = "dustpan-launcher: cleanup mode subreaper: a process of a step can stay after a crash of the launcher.\n"

// noCodeNote is the line that the launcher writes in the log of the first step of a job
// that names no commit.
const noCodeNote = "dustpan-launcher: the job has no code: the steps run in an empty directory\n"

// TestLauncher drives the real launcher binary against the server of each
// store: a fake runner claims the phase of a started job and hands the
// handoff token to the launcher on a pipe. The launcher runs the steps of
// the phase, sends their logs and finishes the phase.
func TestLauncher(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher runs steps on Linux only")
	}

	if !onMemoryVolume() {
		t.Skip("the launcher needs " + memoryDir + " on tmpfs")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	bin := buildLauncherBinary(t)

	t.Run("one_phase", func(t *testing.T) {
		t.Parallel()

		for _, store := range stores {
			t.Run(string(store), func(t *testing.T) {
				t.Parallel()

				onePhase(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store), bin)
			})
		}
	})
}

// onePhase starts a plan job, claims its phase, runs the launcher on it and
// reads the phase and the log back.
func onePhase(t *testing.T, env *e2e.Env, bin string) {
	t.Helper()

	c := claimAPhase(t, env)
	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	code, stderr := runLauncher(t, env, bin, c.handoff)
	if code != int(launcher.ExitOK) {
		t.Fatalf("the launcher ended with %d, want 0:\n%s", code, stderr)
	}

	if strings.Contains(stderr, c.handoff) {
		t.Fatal("the messages of the launcher hold the handoff token")
	}

	readsThePhase(t, env, c.job)

	if env.InProcess() {
		// The server log and the stored log are read from the binary server.
		return
	}

	if found := env.ServerLogHolds(t, c.handoff); len(found) > 0 {
		t.Fatal("the server log holds the handoff token")
	}

	// The default plan steps of OpenTofu run the program "tofu", which is a
	// link to echo here: the log holds the arguments of the step after the
	// lines of the launcher.
	want := subreaperNote + noCodeNote + "init -input=false\n"
	if got := env.JobStepLog(t.Context(), t, e2e.Namespace, c.job, "init"); got != want {
		t.Fatalf("stored log of init = %q, want %q", got, want)
	}
}

// readsThePhase reads the job through the API: the phase has the records of
// its two steps with the exit code 0 and a closed log each.
func readsThePhase(t *testing.T, env *e2e.Env, jobID string) {
	t.Helper()

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the job that the launcher ran", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, jobID), Body: "", Want: http.StatusOK, Scheme: "token",
		Check: checkLauncherJob,
	})
}

// launcherJob is the part of the job document that the launcher test reads.
type launcherJob struct {
	State  string          `json:"state"`
	Phases []launcherPhase `json:"phases"`
}

// launcherPhase is a phase of launcherJob.
type launcherPhase struct {
	Kind       string         `json:"kind"`
	FinishedAt *time.Time     `json:"finishedAt"`
	Steps      []launcherStep `json:"steps"`
}

// launcherStep is the record of a step of launcherPhase.
type launcherStep struct {
	Name        string       `json:"name"`
	ExitCode    *int         `json:"exitCode"`
	CleanupMode string       `json:"cleanupMode"`
	Log         *launcherLog `json:"log"`
}

// endedWith reports whether the step has the exit code want. A step with no result
// has none.
func (s *launcherStep) endedWith(want int) bool { return s.ExitCode != nil && *s.ExitCode == want }

// result names the exit code of the step for a message.
func (s *launcherStep) result() string {
	if s.ExitCode == nil {
		return "no result"
	}

	return "exit " + strconv.Itoa(*s.ExitCode)
}

// launcherLog is the log of launcherStep.
type launcherLog struct {
	Closed bool `json:"closed"`
}

// checkLauncherJob checks that the plan phase ended and that its two steps
// ended with the exit code 0, each with a closed log.
func checkLauncherJob(body string) error {
	var doc launcherJob
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return fmt.Errorf("decode job: %w", err)
	}

	if len(doc.Phases) == 0 || doc.Phases[0].Kind != "plan" || doc.Phases[0].FinishedAt == nil {
		return fmt.Errorf("%w: state %s, phases %s", errLauncherRun, doc.State, body)
	}

	names := make([]string, 0, len(doc.Phases[0].Steps))

	for _, s := range doc.Phases[0].Steps {
		if !s.endedWith(0) || s.Log == nil || !s.Log.Closed {
			return fmt.Errorf("%w: step %s: %s, log %+v", errLauncherRun, s.Name, s.result(), s.Log)
		}

		if s.CleanupMode != "subreaper" {
			return fmt.Errorf("%w: step %s: cleanup mode %q, want subreaper", errLauncherRun, s.Name, s.CleanupMode)
		}

		names = append(names, s.Name)
	}

	if strings.Join(names, ",") != "init,plan" || doc.State != "succeeded" {
		return fmt.Errorf("%w: state %s, steps %v; want succeeded with init and plan", errLauncherRun, doc.State, names)
	}

	return nil
}

// buildLauncherBinary builds cmd/dustpan-launcher with no cgo.
func buildLauncherBinary(t *testing.T) string {
	t.Helper()

	return buildProgram(t, launcher.Binary, "opendustpan.org/opendustpan/cmd/dustpan-launcher")
}

// buildProgram builds the static program of the package pkg and returns its path.
// The file has the name name.
func buildProgram(t *testing.T, name, pkg string) string {
	t.Helper()

	bin := filepath.Join(t.TempDir(), name)

	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("find the go tool: %v", err)
	}

	cmd := process(goBin, []string{"build", "-o", bin, pkg},
		append(os.Environ(), "CGO_ENABLED=0"))

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, out)
	}

	return bin
}

// answerShow is the part of a tofu shim that answers the command show with a
// readable plan and does nothing else.
const answerShow = `if [ "$1" = show ]; then echo '{}'; exit; fi
`

// writePlan is the part of a tofu shim that writes the plan file which the
// argument -out names, and the readable plan of the command show. The launcher
// fails a plan phase that leaves one of them out.
const writePlan = `for a in "$@"; do case "$a" in -out=*) echo plan > "${a#-out=}" ;; esac; done
` + answerShow

// runLauncher runs the launcher binary in the mode run against env, with the
// handoff token on the pipe of file descriptor 3, and returns its exit code
// and its messages. The program "tofu" on its PATH is a test shim: a link to
// echo in a temporary directory of this test, which no build ships.
func runLauncher(t *testing.T, env *e2e.Env, bin, handoff string) (int, string) {
	t.Helper()

	// The shim is a script and not a link to echo: on a host where echo is a
	// multi-call binary, a link with another name fails with exit code 1.
	return runLauncherWith(t, env, bin, handoff, "#!/bin/sh\necho \"$@\"\n"+writePlan)
}

// runLauncherWith is runLauncher with the text of the tofu shim.
func runLauncherWith(t *testing.T, env *e2e.Env, bin, handoff, shim string) (int, string) {
	t.Helper()

	cmd, stderr := startLauncherWith(t, env, bin, handoff, shim)

	return waitLauncher(t, cmd), stderr.String()
}

// startLauncherWith starts the launcher of runLauncherWith and does not wait
// for its end. The caller reads the buffer after waitLauncher.
func startLauncherWith(t *testing.T, env *e2e.Env, bin, handoff, shim string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()

	return startLauncher(t, env, &launcherCall{
		bin: bin, handoff: handoff, shim: shim, workDir: t.TempDir(), attr: nil,
	})
}

// launcherCall is one start of the launcher binary.
type launcherCall struct {
	bin, handoff string
	// shim is the text of the program "tofu".
	shim string
	// workDir is the value of --work-dir.
	workDir string
	// attr are the process attributes. Nil gives those of the test.
	attr *syscall.SysProcAttr
}

// startLauncher starts the launcher for call and does not wait for its end. The
// caller reads the buffer after waitLauncher.
func startLauncher(t *testing.T, env *e2e.Env, call *launcherCall) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()

	tools := filepath.Join(t.TempDir(), "test-shim-bin")
	if err := os.Mkdir(tools, 0o700); err != nil {
		t.Fatalf("make the test shim directory: %v", err)
	}

	writeShim(t, tools, call.shim)

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}

	if _, err = w.WriteString(call.handoff); err != nil {
		t.Fatalf("write the handoff: %v", err)
	}

	if err = w.Close(); err != nil {
		t.Fatalf("close the handoff pipe: %v", err)
	}

	// The launcher gets PATH and the certificate of the server only. The
	// handoff token is never in an argument or a variable.
	var stderr bytes.Buffer

	cmd := process(call.bin, []string{
		"run", "--server", env.URL, "--handoff", "pipe", "--work-dir", call.workDir, "--secrets-dir", memoryDir,
	}, []string{"PATH=" + tools + string(os.PathListSeparator) + os.Getenv("PATH"), "SSL_CERT_FILE=" + env.CABundle()})
	cmd.SysProcAttr = call.attr
	cmd.ExtraFiles = []*os.File{r}
	cmd.Stderr = &stderr

	err = cmd.Start()
	if closeErr := r.Close(); closeErr != nil {
		t.Errorf("close the read end: %v", closeErr)
	}

	if err != nil {
		t.Fatalf("start the launcher: %v", err)
	}

	return cmd, &stderr
}

// waitLauncher waits for the end of the launcher, at most launcherLimit.
func waitLauncher(t *testing.T, cmd *exec.Cmd) int {
	t.Helper()

	done := make(chan error, 1)

	go func() { done <- cmd.Wait() }()

	timer := time.NewTimer(launcherLimit)
	defer timer.Stop()

	select {
	case err := <-done:
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatalf("wait for the launcher: %v", err)
		}
	case <-timer.C:
		if err := cmd.Process.Kill(); err != nil {
			t.Errorf("kill the launcher: %v", err)
		}

		waitErr := <-done
		t.Fatalf("the launcher did not end in %v: %v", launcherLimit, waitErr)
	}

	return cmd.ProcessState.ExitCode()
}

// process returns the process of the program at the absolute path prog with
// args and the environment env: no shell, no lookup.
func process(prog string, args, env []string) *exec.Cmd {
	return &exec.Cmd{
		Path: prog, Args: append([]string{prog}, args...), Env: env, Dir: "", Stdin: nil, Stdout: nil, Stderr: nil,
		ExtraFiles: nil, SysProcAttr: nil, Process: nil, ProcessState: nil, Err: nil, Cancel: nil, WaitDelay: 0,
	}
}

// onMemoryVolume reports whether memoryDir passes the check of the launcher
// for a memory-backed volume.
func onMemoryVolume() bool {
	made, err := (launcher.TmpfsVolume{}).Prepare(memoryDir)
	if err != nil {
		return false
	}

	return os.Remove(made) == nil
}

// writeShim writes the executable script "tofu" with the text body in dir.
func writeShim(t *testing.T, dir, body string) {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open the test shim directory: %v", err)
	}

	f, err := root.OpenFile("tofu", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatalf("create the tofu test shim: %v", err)
	}

	if _, err = f.WriteString(body); err != nil {
		t.Fatalf("write the tofu test shim: %v", err)
	}

	if err = f.Close(); err != nil {
		t.Fatalf("close the tofu test shim: %v", err)
	}

	if err = root.Close(); err != nil {
		t.Fatalf("close the test shim directory: %v", err)
	}
}

// TestLauncherSweepsASetsidEscapee drives the real launcher binary with a step
// that leaves a process in its own session. The group kill of the step cannot
// reach it. The sweep ends it: after the launcher ended, the process is gone,
// the log of the step holds the mode line and one sweep record, and the jobs
// API shows the mode.
func TestLauncherSweepsASetsidEscapee(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher runs steps on Linux only")
	}

	if !onMemoryVolume() {
		t.Skip("the launcher needs " + memoryDir + " on tmpfs")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	bin := buildLauncherBinary(t)

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			escapee(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store), bin)
		})
	}
}

// escapee runs a phase whose first step leaves a sleeping process in its own
// session, and checks the sweep.
func escapee(t *testing.T, env *e2e.Env, bin string) {
	t.Helper()

	c := claimAPhase(t, env)
	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	pidFile := filepath.Join(t.TempDir(), "escapee.pid")

	// The first call of the shim (the step init) starts the escapee in a new
	// session and waits until it wrote its process ID. Any other call echoes.
	shim := "#!/bin/sh\n" +
		"if [ \"$1\" = init ]; then\n" +
		"  setsid sh -c 'echo $$ > " + pidFile + "; exec sleep 1000' </dev/null >/dev/null 2>&1 &\n" +
		"  while [ ! -s " + pidFile + " ]; do :; done\n" +
		"fi\n" +
		"echo \"$@\"\n" + writePlan

	code, stderr := runLauncherWith(t, env, bin, c.handoff, shim)
	if code != int(launcher.ExitOK) {
		t.Fatalf("the launcher ended with %d, want 0:\n%s", code, stderr)
	}

	pidDir, err := os.OpenRoot(filepath.Dir(pidFile))
	if err != nil {
		t.Fatalf("open the directory of the process ID file: %v", err)
	}

	defer func() {
		if closeErr := pidDir.Close(); closeErr != nil {
			t.Errorf("close the directory of the process ID file: %v", closeErr)
		}
	}()

	raw, err := pidDir.ReadFile(filepath.Base(pidFile))
	if err != nil {
		t.Fatalf("read the process ID of the escapee: %v", err)
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("the process ID of the escapee %q: %v", raw, err)
	}

	// The launcher ended, so the process is gone, or it would have outlived
	// the launcher: the sweep ended it and the launcher reaped it.
	if kerr := syscall.Kill(pid, 0); !errors.Is(kerr, syscall.ESRCH) {
		t.Fatalf("kill(%d, 0) = %v, want ESRCH: the sweep left the escapee:\n%s", pid, kerr, stderr)
	}

	readsThePhase(t, env, c.job)

	if env.InProcess() {
		return
	}

	log := env.JobStepLog(t.Context(), t, e2e.Namespace, c.job, "init")
	if !strings.HasPrefix(log, subreaperNote) ||
		strings.Count(log, "dustpan-launcher: the process sweep ended process "+strconv.Itoa(pid)+" (sleep).") != 1 {
		t.Fatalf("stored log of init = %q, want the mode line and one sweep record of process %d", log, pid)
	}
}

// TestLauncherStepsRunWithoutAShell drives the real launcher binary with a
// shim that records how it was started: its parent process and its arguments.
// The launcher starts a step with an argument list and no shell, so the parent
// of the program is the launcher and each argument is one word.
func TestLauncherStepsRunWithoutAShell(t *testing.T) {
	t.Parallel()

	for _, store := range launcherStores(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			noShell(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store), buildLauncherBinary(t))
		})
	}
}

// launcherStores returns the stores that the launcher tests drive. It skips the
// test on a host that cannot run the launcher.
func launcherStores(t *testing.T) []e2e.Store {
	t.Helper()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher runs steps on Linux only")
	}

	if !onMemoryVolume() {
		t.Skip("the launcher needs " + memoryDir + " on tmpfs")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	return stores
}

// noShell runs a plan phase with a recording shim and checks what it saw.
func noShell(t *testing.T, env *e2e.Env, bin string) {
	t.Helper()

	c := claimAPhase(t, env)
	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	seen := filepath.Join(t.TempDir(), "seen")

	// The shim appends the name of its parent process and each of its
	// arguments in brackets to the file, one block for each call. It reads
	// the name from comm: the exe link needs ptrace access and is empty on
	// some hosts.
	shim := "#!/bin/sh\n" +
		"{\n" +
		"  printf 'parent=%s\\n' \"$(cat /proc/$PPID/comm)\"\n" +
		"  printf 'arg=[%s]\\n' \"$@\"\n" +
		"} >> " + seen + "\n" + writePlan

	code, stderr := runLauncherWith(t, env, bin, c.handoff, shim)
	if code != int(launcher.ExitOK) {
		t.Fatalf("the launcher ended with %d, want 0:\n%s", code, stderr)
	}

	root, err := os.OpenRoot(filepath.Dir(seen))
	if err != nil {
		t.Fatalf("open the directory of the shim record: %v", err)
	}

	got, err := root.ReadFile(filepath.Base(seen))
	if err != nil {
		t.Fatalf("read what the shim saw: %v", err)
	}

	if err = root.Close(); err != nil {
		t.Fatalf("close the directory of the shim record: %v", err)
	}

	// The kernel keeps at most 15 bytes of the name in comm.
	parent := filepath.Base(bin)
	if len(parent) > 15 {
		parent = parent[:15]
	}

	// As user 0, the launcher starts itself again without capabilities through
	// /proc/self/exe, and the kernel then takes the name from that path.
	if os.Geteuid() == 0 {
		parent = "exe"
	}

	want := "parent=" + parent + "\narg=[init]\narg=[-input=false]\n" +
		"parent=" + parent + "\narg=[plan]\narg=[-input=false]\narg=[-out=tfplan]\n" +
		"parent=" + parent + "\narg=[show]\narg=[-json]\narg=[tfplan]\n"
	if string(got) != want {
		t.Fatalf("the shim saw:\n%s\nwant:\n%s", got, want)
	}

	readsThePhase(t, env, c.job)
}

// TestLauncherReportsOneExit drives the real launcher binary through a plan
// phase and then asks for a new handoff token of the same claim: the phase
// has ended, so the server answers claim-lost and no second report is possible.
func TestLauncherReportsOneExit(t *testing.T) {
	t.Parallel()

	for _, store := range launcherStores(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			oneExit(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store), buildLauncherBinary(t))
		})
	}
}

// oneExit runs a phase with the launcher and then asks for a new handoff token
// of the same claim.
func oneExit(t *testing.T, env *e2e.Env, bin string) {
	t.Helper()

	c := claimAPhase(t, env)
	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	code, stderr := runLauncher(t, env, bin, c.handoff)
	if code != int(launcher.ExitOK) {
		t.Fatalf("the launcher ended with %d, want 0:\n%s", code, stderr)
	}

	readsThePhase(t, env, c.job)

	status, body := c.runner.HandoffStatus(t.Context(), t, c.operation)
	if status != http.StatusConflict || !strings.Contains(string(body), protocol.ErrorClaimLost) {
		t.Fatalf("second handoff = %d %s, want 409 %s", status, body, protocol.ErrorClaimLost)
	}
}
