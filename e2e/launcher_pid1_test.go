//go:build e2e && launcherpid1

package e2e_test

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// The steps of this file start the real launcher as process 1 of a container
// with docker run, from the test image of e2e/testdata/launcher-pid1. They run
// with make launcher-pid1-smoke only (the build tag launcherpid1), never in
// make e2e. They need Docker, and they never skip: a step that cannot start a
// container fails with the docker error.

const (
	// pid1ImageRepository is the repository of the test image. Each test adds
	// a random tag and removes the image at its end.
	pid1ImageRepository = "opendustpan-e2e-launcher-pid1"
	// pid1BuildLimit is the longest build of the test image.
	pid1BuildLimit = 10 * time.Minute
	// pid1RunLimit is the longest run of one container.
	pid1RunLimit = 3 * time.Minute
	// pid1StopLimit is the longest run of the container after a step sends
	// SIGTERM to the launcher.
	pid1StopLimit = 30 * time.Second
	// pid1GoneLimit is the longest wait for the end of a process after the
	// kill of the launcher.
	pid1GoneLimit = 30 * time.Second
	// pid1PollEvery is the interval of each poll of docker top and of a
	// process.
	pid1PollEvery = 200 * time.Millisecond
	// pid1MountPerm is the mode of a file that the container reads. The
	// launcher runs as user 0 with no capability, so it reads only a file
	// that every user can read. The files hold the mode of the step helper
	// and the public certificate of the server.
	pid1MountPerm = 0o644
	// pid1ContextPerm is the mode of a file of the build context.
	pid1ContextPerm = 0o600
	// pid1Note is the first line of the log of each step of a launcher as
	// process 1.
	pid1Note = "dustpan-launcher: cleanup mode pid1: the launcher ends every process of its namespace after each step.\n"
	// pid1StartLine is the part of the start line of the launcher log that
	// names the mode.
	pid1StartLine = "cleanup mode pid1"
	// pid1Marker is the file that the step helper writes in mode marker.
	pid1Marker = "/work/step-helper-started"
	// dockerStartFailed is the exit code of docker run when the container
	// does not start. 126 and 127 are the codes of a command that cannot run.
	dockerStartFailed = 125
	// pid1SignalExitBase is the first exit code of a process that a signal ended.
	pid1SignalExitBase = 128
)

var (
	errPID1Run = errors.New("the phase that the launcher ran as process 1 is not as expected")

	// stepChildPID finds the process ID that the step helper writes for its
	// child or for the grandchild of its daemon.
	stepChildPID = regexp.MustCompile(`(?m)^(?:child|daemon) (\d+)$`)
)

// dockerResult is the end of a docker command.
type dockerResult struct {
	stdout string
	stderr string
	code   int
}

// dockerRun is a docker command that runs in the background.
type dockerRun struct {
	cmd    *exec.Cmd
	stdout bytes.Buffer
	stderr bytes.Buffer
	done   chan error
}

// dockerBinary finds the docker command. A machine with no docker fails the
// test: the steps of this file never skip.
func dockerBinary(t *testing.T) string {
	t.Helper()

	bin, err := exec.LookPath("docker")
	if err != nil {
		t.Fatalf("find the docker command: %v", err)
	}

	return bin
}

// startDocker starts docker with args and with stdin on its standard input.
// It logs the command line: no argument holds a secret.
func startDocker(t *testing.T, stdin string, args ...string) *dockerRun {
	t.Helper()

	t.Logf("docker %s", strings.Join(args, " "))

	run := &dockerRun{
		cmd: process(dockerBinary(t), args, os.Environ()), stdout: bytes.Buffer{}, stderr: bytes.Buffer{},
		done: make(chan error, 1),
	}
	run.cmd.Stdout = &run.stdout
	run.cmd.Stderr = &run.stderr

	if stdin != "" {
		run.cmd.Stdin = strings.NewReader(stdin)
	}

	if err := run.cmd.Start(); err != nil {
		t.Fatalf("start docker %s: %v", args[0], err)
	}

	go func() { run.done <- run.cmd.Wait() }()

	return run
}

// wait waits for the end of the docker command, at most limit. At the limit
// it kills the command and fails the test.
func (r *dockerRun) wait(t *testing.T, limit time.Duration) dockerResult {
	t.Helper()

	timer := time.NewTimer(limit)
	defer timer.Stop()

	select {
	case err := <-r.done:
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatalf("wait for docker: %v", err)
		}
	case <-timer.C:
		if err := r.cmd.Process.Kill(); err != nil {
			t.Errorf("kill docker: %v", err)
		}

		waitErr := <-r.done
		t.Fatalf("docker %s did not end in %v: %v\n%s", r.cmd.Args[1], limit, waitErr, r.stderr.String())
	}

	return dockerResult{stdout: r.stdout.String(), stderr: r.stderr.String(), code: r.cmd.ProcessState.ExitCode()}
}

// docker runs docker with args, at most limit, and fails the test on an exit
// code other than 0.
func docker(t *testing.T, limit time.Duration, args ...string) {
	t.Helper()

	res := startDocker(t, "", args...).wait(t, limit)
	if res.code != 0 {
		t.Fatalf("docker %s ended with %d:\n%s%s", strings.Join(args, " "), res.code, res.stdout, res.stderr)
	}
}

// buildLauncherPID1Image builds the launcher and the step helper with no cgo,
// builds the test image from them and returns its tag. It removes the image
// at the end of the test. It then starts the image with no argument, with no
// capability, to show that the image starts: the launcher refuses the empty
// argument list with its usage code.
func buildLauncherPID1Image(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("find the go tool: %v", err)
	}

	for _, b := range []struct{ out, pkg string }{
		{launcher.Binary, "opendustpan.org/opendustpan/cmd/dustpan-launcher"},
		{"step-helper", "opendustpan.org/opendustpan/e2e/launcherpid1/stephelper"},
	} {
		cmd := process(goBin, []string{"build", "-o", filepath.Join(dir, b.out), b.pkg},
			append(os.Environ(), "CGO_ENABLED=0"))

		if out, buildErr := cmd.CombinedOutput(); buildErr != nil {
			t.Fatalf("build %s: %v\n%s", b.pkg, buildErr, out)
		}
	}

	copyPID1File(t, filepath.Join("testdata", "launcher-pid1", "Dockerfile"), filepath.Join(dir, "Dockerfile"),
		pid1ContextPerm)

	tag := pid1ImageRepository + ":" + randomHex(t)
	docker(t, pid1BuildLimit, "build", "--tag", tag, dir)

	t.Cleanup(func() {
		res := startDocker(t, "", "image", "rm", tag).wait(t, pid1RunLimit)
		if res.code != 0 {
			t.Errorf("remove the image %s: exit %d\n%s", tag, res.code, res.stderr)
		}
	})

	res := startDocker(t, "", "run", "--rm", "--cap-drop=ALL", "--security-opt", "no-new-privileges", tag).
		wait(t, pid1RunLimit)
	t.Logf("the image with no argument: exit %d\n%s", res.code, res.stderr)

	if res.code != int(launcher.ExitUsage) {
		t.Fatalf("the launcher of the image with no argument ended with %d, want the usage code %d:\n%s",
			res.code, launcher.ExitUsage, res.stderr)
	}

	return tag
}

// randomHex returns 8 random bytes in hex.
func randomHex(t *testing.T) string {
	t.Helper()

	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("random tag: %v", err)
	}

	return hex.EncodeToString(b)
}

// copyPID1File copies the file src to dst with the mode perm, through a root on
// each directory.
func copyPID1File(t *testing.T, src, dst string, perm os.FileMode) {
	t.Helper()

	from, err := os.OpenRoot(filepath.Dir(src))
	if err != nil {
		t.Fatalf("open %s: %v", filepath.Dir(src), err)
	}

	defer closeRoot(t, from)

	body, err := from.ReadFile(filepath.Base(src))
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}

	writeMounted(t, dst, body, perm)
}

// writeMounted writes body to the file path with the mode perm, through a
// root on its directory.
func writeMounted(t *testing.T, path string, body []byte, perm os.FileMode) {
	t.Helper()

	to, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatalf("open %s: %v", filepath.Dir(path), err)
	}

	defer closeRoot(t, to)

	if err := to.WriteFile(filepath.Base(path), body, perm); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// pid1Phase is a claimed phase and the docker run arguments that hand it to
// the launcher as process 1.
type pid1Phase struct {
	env  *e2e.Env
	c    claimed
	name string
	args []string
}

// newPID1Phase starts a server on store, claims a plan phase and prepares the
// container of the launcher: the mode of the step helper and the certificate
// of the server are files that the container reads.
func newPID1Phase(t *testing.T, store e2e.Store, image, mode string) *pid1Phase {
	t.Helper()

	env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
	c := claimAPhase(t, env)
	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	dir := t.TempDir()
	modeFile := filepath.Join(dir, "step-helper-mode")
	caFile := filepath.Join(dir, "ca.pem")

	writeMounted(t, modeFile, []byte(mode+"\n"), pid1MountPerm)
	copyPID1File(t, env.CABundle(), caFile, pid1MountPerm)

	name := "opendustpan-e2e-pid1-" + randomHex(t)

	// The handoff token goes on standard input, never in an argument.
	args := []string{
		"run", "-i", "--rm", "--name", name, "--network", "host",
		"--cap-drop=ALL", "--security-opt", "no-new-privileges",
		"--tmpfs", "/work:mode=0700,uid=65532,gid=65532",
		"-e", "SSL_CERT_FILE=/ca.pem",
		"-v", caFile + ":/ca.pem:ro",
		"-v", modeFile + ":/step-helper-mode:ro",
		image,
		"run", "--server", env.URL, "--handoff", "stdin", "--work-dir", "/work", "--secrets-dir", "/dev/shm",
	}

	return &pid1Phase{env: env, c: c, name: name, args: args}
}

// start starts the container with the handoff token on its standard input.
func (p *pid1Phase) start(t *testing.T) *dockerRun {
	t.Helper()

	return startDocker(t, p.c.handoff, p.args...)
}

// checkStart fails the test when docker could not start the container, when
// the launcher log does not name the mode pid1, or when the messages hold the
// handoff token.
func (p *pid1Phase) checkStart(t *testing.T, res dockerResult) {
	t.Helper()

	if res.code >= dockerStartFailed {
		t.Fatalf("docker could not start the container: exit %d\n%s", res.code, res.stderr)
	}

	if !strings.Contains(res.stderr, pid1StartLine) {
		t.Fatalf("the launcher log does not hold %q:\n%s", pid1StartLine, res.stderr)
	}

	if strings.Contains(res.stdout+res.stderr, p.c.handoff) {
		t.Fatal("the messages of the launcher hold the handoff token")
	}
}

// pid1Job is the part of the job document that the steps of this file read.
type pid1Job struct {
	State  string          `json:"state"`
	Reason string          `json:"reason"`
	Phases []launcherPhase `json:"phases"`
}

// readJob reads the job through the API and checks it with check.
func (p *pid1Phase) readJob(t *testing.T, check func(doc *pid1Job, body string) error) {
	t.Helper()

	p.env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the job that the launcher ran as process 1", Method: http.MethodGet,
		Path: jobPath(e2e.Namespace, p.c.job), Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			var doc pid1Job
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("decode job: %w", err)
			}

			return check(&doc, body)
		},
	})
}

// checkSucceededPID1 checks that the plan phase ended and that its steps init
// and plan ended with the exit code 0, each with a closed log and the mode
// pid1.
func checkSucceededPID1(doc *pid1Job, body string) error {
	if len(doc.Phases) == 0 || doc.Phases[0].Kind != "plan" || doc.Phases[0].FinishedAt == nil {
		return fmt.Errorf("%w: state %s, phases %s", errPID1Run, doc.State, body)
	}

	names := make([]string, 0, len(doc.Phases[0].Steps))

	for _, s := range doc.Phases[0].Steps {
		if s.ExitCode != 0 || s.Log == nil || !s.Log.Closed || s.CleanupMode != "pid1" {
			return fmt.Errorf("%w: step %s: exit %d, log %+v, cleanup mode %q", errPID1Run, s.Name, s.ExitCode, s.Log,
				s.CleanupMode)
		}

		names = append(names, s.Name)
	}

	if strings.Join(names, ",") != "init,plan" || doc.State != "succeeded" {
		return fmt.Errorf("%w: state %s, steps %v; want succeeded with init and plan", errPID1Run, doc.State, names)
	}

	return nil
}

// TestLauncherPID1SweepsASetsidEscapee runs a step that leaves a child in its
// own session. The launcher is process 1: the sweep ends the child after the
// step, and the log of the step holds the mode line and one record of it.
func TestLauncherPID1SweepsASetsidEscapee(t *testing.T) {
	t.Parallel()

	sweepsALeftProcess(t, "setsid-child")
}

// TestLauncherPID1SweepsADoubleForkDaemon runs a step whose child starts a
// daemon in its own session and ends. The sweep ends the daemon after the
// step, and the log of the step holds one record of it.
func TestLauncherPID1SweepsADoubleForkDaemon(t *testing.T) {
	t.Parallel()

	sweepsALeftProcess(t, "double-fork")
}

// sweepsALeftProcess runs a phase whose step init leaves a process in the
// mode of the step helper, and checks the sweep of it on each store.
func sweepsALeftProcess(t *testing.T, mode string) {
	t.Helper()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	image := buildLauncherPID1Image(t)

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			p := newPID1Phase(t, store, image, mode)

			res := p.start(t).wait(t, pid1RunLimit)
			p.checkStart(t, res)

			if res.code != int(launcher.ExitOK) {
				t.Fatalf("the launcher ended with %d, want 0:\n%s", res.code, res.stderr)
			}

			p.readJob(t, checkSucceededPID1)

			if p.env.InProcess() {
				t.Fatal("the steps of the launcher as process 1 read the stored log: run them with E2E_SERVER=binary")
			}

			log := p.env.JobStepLog(t.Context(), t, e2e.Namespace, p.c.job, "init")

			m := stepChildPID.FindStringSubmatch(log)
			if !strings.HasPrefix(log, pid1Note) || m == nil {
				t.Fatalf("stored log of init = %q, want the mode line and the process ID of the left process", log)
			}

			if n := strings.Count(log, "dustpan-launcher: the process sweep ended process "+m[1]+" ("); n != 1 {
				t.Fatalf("stored log of init = %q, want one sweep record of process %s, not %d", log, m[1], n)
			}
		})
	}
}

// TestLauncherPID1StopOnStepSignalIsRecorded runs a step that sends SIGTERM
// to process 1. The launcher handles the signal: it stops the step, finishes
// the phase with the stop reason, and the container ends.
func TestLauncherPID1StopOnStepSignalIsRecorded(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	image := buildLauncherPID1Image(t)

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			p := newPID1Phase(t, store, image, "term-pid1")

			// The wait fails the test when the container runs longer than
			// pid1StopLimit.
			res := p.start(t).wait(t, pid1StopLimit)
			p.checkStart(t, res)

			const want = "step init: the launcher got a stop signal"

			p.readJob(t, func(doc *pid1Job, body string) error {
				// A stop leaves the phase open. The record of the stop is the reason
				// of the job and the closed log of the step that the stop ended.
				if len(doc.Phases) == 0 || len(doc.Phases[0].Steps) == 0 || doc.Phases[0].Steps[0].Log == nil ||
					!doc.Phases[0].Steps[0].Log.Closed || !strings.Contains(doc.Reason, want) {
					return fmt.Errorf("%w: state %s, reason %q, want the reason %q: %s", errPID1Run, doc.State,
						doc.Reason, want, body)
				}

				return nil
			})

			if p.env.InProcess() {
				t.Fatal("the steps of the launcher as process 1 read the stored log: run them with E2E_SERVER=binary")
			}

			stepLog := p.env.JobStepLog(t.Context(), t, e2e.Namespace, p.c.job, "init")
			if !strings.HasPrefix(stepLog, pid1Note) {
				t.Fatalf("stored log of init = %q, want the mode line", stepLog)
			}
		})
	}
}

// TestLauncherPID1CrashEndsTheNamespace runs a step that leaves a child in
// its own session and keeps running. The test kills the launcher with
// SIGKILL from outside the container. The kernel then ends every process of
// the namespace: the host process of the child is gone.
func TestLauncherPID1CrashEndsTheNamespace(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	image := buildLauncherPID1Image(t)

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			p := newPID1Phase(t, store, image, "marker "+pid1Marker)
			run := p.start(t)

			hostPID := p.childHostPID(t, run)

			docker(t, pid1RunLimit, "kill", "--signal", "KILL", p.name)

			res := run.wait(t, pid1RunLimit)
			// The kill gives the exit code 137 (128 and the signal), not a start failure.
			if res.code >= dockerStartFailed && res.code < pid1SignalExitBase {
				t.Fatalf("docker could not start the container: exit %d\n%s", res.code, res.stderr)
			}

			if !poll(pid1GoneLimit, func() bool { return errors.Is(syscall.Kill(hostPID, 0), syscall.ESRCH) }) {
				t.Fatalf("the host process %d of the child is still there %v after the kill of the launcher",
					hostPID, pid1GoneLimit)
			}
		})
	}
}

// childHostPID polls docker top until it lists the child of the step helper,
// and returns its host process ID. It fails the test when the container ends
// first or at pid1RunLimit.
func (p *pid1Phase) childHostPID(t *testing.T, run *dockerRun) int {
	t.Helper()

	hostPID := 0

	found := poll(pid1RunLimit, func() bool {
		if run.ended() {
			return true
		}

		res := startDocker(t, "", "top", p.name, "-o", "pid,args").wait(t, pid1RunLimit)
		if res.code == 0 {
			hostPID = childInTop(res.stdout)
		}

		return hostPID > 0
	})

	if !found || hostPID == 0 {
		t.Fatalf("docker top did not list the child of the step helper:\n%s", run.stderr.String())
	}

	return hostPID
}

// ended reports whether the docker command ended. It keeps the end for wait.
func (r *dockerRun) ended() bool {
	select {
	case err := <-r.done:
		r.done <- err

		return true
	default:
		return false
	}
}

// childInTop returns the host process ID of the child of the step helper in
// the output of docker top with the columns pid and args, or 0.
func childInTop(out string) int {
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[1] != "step-helper-child" || fields[2] != "sleep" {
			continue
		}

		if pid, err := strconv.Atoi(fields[0]); err == nil && pid > 0 {
			return pid
		}
	}

	return 0
}

// poll calls done every pid1PollEvery until it reports true, at most limit.
// It reports whether done reported true.
func poll(limit time.Duration, done func() bool) bool {
	deadline := time.NewTimer(limit)
	defer deadline.Stop()

	tick := time.NewTicker(pid1PollEvery)
	defer tick.Stop()

	for {
		if done() {
			return true
		}

		select {
		case <-deadline.C:
			return false
		case <-tick.C:
		}
	}
}
