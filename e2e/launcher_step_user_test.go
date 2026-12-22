//go:build e2e

package e2e_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/launcher"
)

// stepUserID is the user and the group of the steps in this file.
const stepUserID = 3000

// executableMode is the mode of the files that the step user executes.
const executableMode os.FileMode = 0o755

// stepUserShim prints the user, the groups and the effective capabilities of
// the step process on one line each.
const stepUserShim = "#!/bin/sh\nid -u\nid -G\ngrep '^CapEff:' /proc/self/status\n" + writePlan

// TestLauncherStepUser drives the real launcher binary as user 0 with exactly
// the capabilities CAP_SETUID and CAP_SETGID and the step user 3000:3000. It
// skips when the host cannot give a launcher with these capabilities.
func TestLauncherStepUser(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher runs steps on Linux only")
	}

	if os.Geteuid() != 0 {
		t.Skip("the step user test needs user 0 to set the step user")
	}

	if _, err := exec.LookPath("setpriv"); err != nil {
		t.Skip("the step user test needs setpriv to drop the capabilities: " + err.Error())
	}

	if !onMemoryVolume() {
		t.Skip("the launcher needs " + memoryDir + " on tmpfs")
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			t.Run("identity", func(t *testing.T) {
				t.Parallel()

				stepRunsAsTheStepUser(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
			})
			t.Run("root_step_user", func(t *testing.T) {
				t.Parallel()

				rootStepUserIsRefused(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
			})
			t.Run("background_process", func(t *testing.T) {
				t.Parallel()

				backgroundProcessEnds(
					t,
					e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store),
					plainBackground,
				)
			})
			t.Run("setsid_escapee", func(t *testing.T) {
				t.Parallel()

				backgroundProcessEnds(
					t,
					e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store),
					setsidBackground,
				)
			})
			t.Run("step_root_removed_and_audited", func(t *testing.T) {
				t.Parallel()

				stepRootGoneAndAudited(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
			})
		})
	}
}

// stepUserDirs holds the directories of one run of the launcher.
type stepUserDirs struct {
	// launcher is the copy of the launcher binary that the step user can run.
	launcher string
	work     string
	tools    string
	secrets  string
	// out is a directory that the step user can write and the test reads.
	out string
}

// stepUserTree makes the directories of one run, so that the step user can
// search them: the work directory, the tool directory with the launcher copy
// and the memory volume directory (mode 0711).
func stepUserTree(t *testing.T) stepUserDirs {
	t.Helper()

	// The step user must search the path, and the parent of t.TempDir has
	// mode 0700. os.Mkdir fails when the random name exists already.
	base := "/var/tmp/step-user-e2e-" + rand.Text()
	if err := os.Mkdir(base, 0o700); err != nil {
		t.Fatalf("make the test directory: %v", err)
	}

	t.Cleanup(func() {
		if rmErr := os.RemoveAll(base); rmErr != nil {
			t.Errorf("remove the test directory: %v", rmErr)
		}
	})

	secrets, err := (launcher.TmpfsVolume{}).Prepare(memoryDir)
	if err != nil {
		t.Fatalf("make the memory volume directory: %v", err)
	}

	t.Cleanup(func() {
		if rmErr := os.RemoveAll(secrets); rmErr != nil {
			t.Errorf("remove the memory volume directory: %v", rmErr)
		}
	})

	work, tools, out := filepath.Join(base, "work"), filepath.Join(base, "tools"), filepath.Join(base, "out")

	for _, d := range []struct {
		path string
		mode os.FileMode
	}{{base, 0o755}, {work, 0o777}, {tools, 0o755}, {out, 0o777}, {secrets, 0o711}} {
		if d.path != base && d.path != secrets {
			if err = os.Mkdir(d.path, d.mode); err != nil {
				t.Fatalf("make %s: %v", d.path, err)
			}
		}

		if err = os.Chmod(d.path, d.mode); err != nil {
			t.Fatalf("chmod %s: %v", d.path, err)
		}
	}

	shared := filepath.Join(base, launcher.Binary)
	buildLauncherTo(t, shared)

	return stepUserDirs{launcher: shared, work: work, tools: tools, secrets: secrets, out: out}
}

// buildLauncherTo builds cmd/dustpan-launcher with no cgo to out, with mode
// 0755, so that the step child (the binary itself) starts as the step user.
func buildLauncherTo(t *testing.T, out string) {
	t.Helper()

	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("find the go tool: %v", err)
	}

	cmd := process(goBin, []string{"build", "-o", out, "opendustpan.org/opendustpan/cmd/dustpan-launcher"},
		append(os.Environ(), "CGO_ENABLED=0"))
	if msg, runErr := cmd.CombinedOutput(); runErr != nil {
		t.Fatalf("build the launcher: %v\n%s", runErr, msg)
	}

	// The step user must execute the launcher copy.
	if err = os.Chmod(out, executableMode); err != nil {
		t.Fatalf("chmod the launcher: %v", err)
	}
}

// launcherGroup is a supplementary group of the launcher. The identity row
// checks that the step does not keep it.
const launcherGroup = "0"

// startStepUserLauncher starts the launcher through setpriv, so that its
// bounding set and its permitted set hold CAP_SETUID and CAP_SETGID only, and
// its group list holds launcherGroup.
func startStepUserLauncher(t *testing.T, env *e2e.Env, handoff string, uid int) (int, string) {
	t.Helper()

	code, stderr, _ := startStepUserLauncherWith(t, env, handoff, uid, func(string) string { return stepUserShim })

	return code, stderr
}

// startStepUserLauncherWith is startStepUserLauncher with the shim text that
// shim makes from the directory that the step user can write. It also returns
// the directories of the run.
func startStepUserLauncherWith(
	t *testing.T, env *e2e.Env, handoff string, uid int, shim func(out string) string,
) (int, string, stepUserDirs) {
	t.Helper()

	dirs := stepUserTree(t)
	writeShim(t, dirs.tools, shim(dirs.out))

	shimPath := filepath.Join(dirs.tools, "tofu")

	// The step user must execute the shim.
	if err := os.Chmod(shimPath, executableMode); err != nil {
		t.Fatalf("chmod the shim: %v", err)
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}

	if _, err = w.WriteString(handoff); err != nil {
		t.Fatalf("write the handoff: %v", err)
	}

	if err = w.Close(); err != nil {
		t.Fatalf("close the handoff pipe: %v", err)
	}

	setpriv, err := exec.LookPath("setpriv")
	if err != nil {
		t.Fatalf("find setpriv: %v", err)
	}

	id := strconv.Itoa(uid)

	var stderr bytes.Buffer

	cmd := process(setpriv, []string{
		"--bounding-set=-all,+setuid,+setgid", "--inh-caps=-all", "--ambient-caps=-all", "--no-new-privs",
		"--groups=" + launcherGroup,
		dirs.launcher, "run", "--server", env.URL, "--handoff", "pipe",
		"--work-dir", dirs.work, "--secrets-dir", dirs.secrets,
		"--step-uid", id, "--step-gid", id,
	}, []string{"PATH=" + dirs.tools + string(os.PathListSeparator) + os.Getenv("PATH"), "SSL_CERT_FILE=" + env.CABundle()})
	cmd.ExtraFiles = []*os.File{r}
	cmd.Stderr = &stderr

	err = cmd.Start()
	if closeErr := r.Close(); closeErr != nil {
		t.Errorf("close the read end: %v", closeErr)
	}

	if err != nil {
		t.Fatalf("start the launcher: %v", err)
	}

	return waitLauncher(t, cmd), stderr.String(), dirs
}

// stepRunsAsTheStepUser checks the identity row: the step reads the user 3000,
// the groups 3000 and no effective capability, the log holds the line of the
// launcher, and the step record in the job API holds runAs.
func stepRunsAsTheStepUser(t *testing.T, env *e2e.Env) {
	t.Helper()

	c := claimAPhase(t, env)
	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	code, stderr := startStepUserLauncher(t, env, c.handoff, stepUserID)
	if code != int(launcher.ExitOK) {
		t.Fatalf("the launcher ended with %d, want 0:\n%s", code, stderr)
	}

	if !strings.Contains(stderr, `msg="steps run as a step user" program=dustpan-launcher uid=3000 gid=3000`) {
		t.Fatalf("the launcher log has no step user line:\n%s", stderr)
	}

	checkRunAs(t, env, c.job)

	// The step log is read last: it stops the binary server.
	log := env.JobStepLog(t.Context(), t, e2e.Namespace, c.job, "init")

	// One block in the order of the shim: the user, then the group list with
	// no other group (no group of user 0 stays), then no effective capability.
	const want = "3000\n3000\nCapEff:\t0000000000000000\n"
	if !strings.Contains(log, want) {
		t.Fatalf("stored log of init = %q, want %q", log, want)
	}
}

// runAsJob is the part of the job document that holds runAs.
type runAsJob struct {
	Phases []runAsPhase `json:"phases"`
}

// runAsPhase is a phase of runAsJob.
type runAsPhase struct {
	Steps []runAsStep `json:"steps"`
}

// runAsStep is a step of runAsPhase.
type runAsStep struct {
	Name  string `json:"name"`
	RunAs *runAs `json:"runAs"`
}

// runAs is the user and the group that a step ran as.
type runAs struct {
	UID uint32 `json:"uid"`
	GID uint32 `json:"gid"`
}

// checkRunAs reads the job through the API and checks that each step of the
// first phase has runAs 3000:3000.
func checkRunAs(t *testing.T, env *e2e.Env, jobID string) {
	t.Helper()

	env.APIStepA(t.Context(), t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read runAs of the steps", Method: "GET",
		Path: jobPath(e2e.Namespace, jobID), Body: "", Want: 200, Scheme: "token",
		Check: func(body string) error {
			var doc runAsJob
			if err := json.Unmarshal([]byte(body), &doc); err != nil {
				return fmt.Errorf("decode job: %w", err)
			}

			if len(doc.Phases) == 0 || len(doc.Phases[0].Steps) == 0 {
				return fmt.Errorf("%w: no step in %s", errLauncherRun, body)
			}

			for _, s := range doc.Phases[0].Steps {
				if s.RunAs == nil || s.RunAs.UID != stepUserID || s.RunAs.GID != stepUserID {
					return fmt.Errorf("%w: step %s runAs = %+v, want 3000:3000", errLauncherRun, s.Name, s.RunAs)
				}
			}

			return nil
		},
	})
}

// rootStepUserIsRefused checks that user 0 as the step user ends the launcher
// with ExitUsage.
func rootStepUserIsRefused(t *testing.T, env *e2e.Env) {
	t.Helper()

	c := claimAPhase(t, env)

	code, stderr := startStepUserLauncher(t, env, c.handoff, 0)
	if code != int(launcher.ExitUsage) {
		t.Fatalf("the launcher ended with %d, want %d (usage):\n%s", code, launcher.ExitUsage, stderr)
	}
}

// readOut returns the content of the file name in the directory out, or ""
// when the file does not exist.
func readOut(t *testing.T, out, name string) string {
	t.Helper()

	root, err := os.OpenRoot(out)
	if err != nil {
		t.Fatalf("open %s: %v", out, err)
	}

	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close %s: %v", out, closeErr)
		}
	}()

	raw, err := root.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}

	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}

	return strings.TrimSpace(string(raw))
}

// background is the way the first step leaves a process.
type background int

const (
	// plainBackground leaves a process in the group of the step.
	plainBackground background = iota
	// setsidBackground leaves a process in its own session.
	setsidBackground
)

// backgroundProcessEnds checks that a process that the first step leaves is
// gone in the second step and after the launcher. With setsidBackground, the
// process leaves the process group, so that only the sweep can end it.
func backgroundProcessEnds(t *testing.T, env *e2e.Env, how background) {
	t.Helper()

	c := claimAPhase(t, env)

	code, stderr, dirs := startStepUserLauncherWith(t, env, c.handoff, stepUserID, func(out string) string {
		start := "sleep 1000 </dev/null >/dev/null 2>&1 & echo $! > " + out + "/pid\n"
		if how == setsidBackground {
			start = "setsid sh -c 'echo $$ > " + out + "/pid; exec sleep 1000' </dev/null >/dev/null 2>&1 &\n" +
				"while [ ! -s " + out + "/pid ]; do :; done\n"
		}

		return "#!/bin/sh\n" +
			"if [ \"$1\" = init ]; then\n" + start + "fi\n" +
			"if [ \"$1\" = plan ]; then kill -0 \"$(cat " + out + "/pid)\" 2>/dev/null && echo alive > " + out + "/alive; fi\n" +
			writePlan + "exit 0\n"
	})
	if code != int(launcher.ExitOK) {
		t.Fatalf("the launcher ended with %d, want 0:\n%s", code, stderr)
	}

	if alive := readOut(t, dirs.out, "alive"); alive != "" {
		t.Fatal("the second step saw the process of the first step")
	}

	pid, err := strconv.Atoi(readOut(t, dirs.out, "pid"))
	if err != nil {
		t.Fatalf("the process ID of the left process: %v", err)
	}

	if kerr := syscall.Kill(pid, 0); !errors.Is(kerr, syscall.ESRCH) {
		t.Fatalf("kill(%d, 0) = %v, want ESRCH: the process outlived the launcher", pid, kerr)
	}
}

// stepRootGoneAndAudited checks that the step root is gone at the end of the
// phase and that the phase has one audit entry of its step user.
func stepRootGoneAndAudited(t *testing.T, env *e2e.Env) {
	t.Helper()

	c := claimAPhase(t, env)

	code, stderr, dirs := startStepUserLauncherWith(t, env, c.handoff, stepUserID,
		func(string) string { return stepUserShim })
	if code != int(launcher.ExitOK) {
		t.Fatalf("the launcher ended with %d, want 0:\n%s", code, stderr)
	}

	left, err := filepath.Glob(filepath.Join(dirs.secrets, "steps-*"))
	if err != nil || len(left) > 0 {
		t.Fatalf("step roots left in the memory volume directory = %v (error %v), want none", left, err)
	}

	status, body, err := env.APIStatus(t.Context(), http.MethodGet,
		"/api/audit/entries?organization="+e2e.Namespace+"&pageSize=200", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("list the audit entries answers %d, %v: %s", status, err, body)
	}

	if count := strings.Count(body, `"runner.phase.step-user"`); count != 1 {
		t.Fatalf("audit entries runner.phase.step-user = %d, want 1: %s", count, body)
	}
}
