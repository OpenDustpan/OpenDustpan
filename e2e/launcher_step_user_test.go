//go:build e2e

package e2e_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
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
const stepUserShim = "#!/bin/sh\nid -u\nid -G\ngrep '^CapEff:' /proc/self/status\n"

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

	work, tools := filepath.Join(base, "work"), filepath.Join(base, "tools")

	for _, d := range []struct {
		path string
		mode os.FileMode
	}{{base, 0o755}, {work, 0o777}, {tools, 0o755}, {secrets, 0o711}} {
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

	return stepUserDirs{launcher: shared, work: work, tools: tools, secrets: secrets}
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

	dirs := stepUserTree(t)
	writeShim(t, dirs.tools, stepUserShim)

	shim := filepath.Join(dirs.tools, "tofu")

	// The step user must execute the shim.
	if err := os.Chmod(shim, executableMode); err != nil {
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

	return waitLauncher(t, cmd), stderr.String()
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
