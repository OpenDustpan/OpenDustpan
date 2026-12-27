//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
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
)

// helperShim asks the credentials helper of OpenTofu for the host of the
// server and for another host, and prints each answer after its label. It uses
// the configuration and the link that the launcher made.
const helperShim = "#!/bin/sh\n" + answerShow + `host="${DUSTPAN_SERVER_URL#*://}"
helper="$HOME/.terraform.d/plugins/terraform-credentials-dustpan"
grep -q 'credentials_helper "dustpan"' "$TF_CLI_CONFIG_FILE" || exit 1
echo "own:"
"$helper" get "$host"
echo "other:"
"$helper" get other.example.invalid
echo "socket:${DUSTPAN_HELPER_SOCKET:+set}"
` + writePlan

// TestLauncherHelperSocket drives the real launcher binary on a job of the
// server: a tool step runs the credentials helper of OpenTofu. The helper gets
// the token for the host of the server through the helper socket, and gets
// nothing for another host. The step log holds the mask in the place of the
// token.
func TestLauncherHelperSocket(t *testing.T) {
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

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
			c := claimAPhase(t, env)
			env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

			code, stderr := runLauncherWith(t, env, bin, c.handoff, helperShim)
			if code != int(launcher.ExitOK) {
				t.Fatalf("the launcher ended with %d, want 0:\n%s", code, stderr)
			}

			readsThePhase(t, env, c.job)

			if env.InProcess() {
				// The stored log is read from the binary server.
				return
			}

			log := env.JobStepLog(t.Context(), t, e2e.Namespace, c.job, "init")
			checkHelperLog(t, log)
		})
	}
}

// checkHelperLog checks the log of the tool step: the answer for the host of
// the server holds the mask, the answer for another host is empty, and the
// variable of the socket was set.
func checkHelperLog(t *testing.T, log string) {
	t.Helper()

	_, after, found := strings.Cut(log, "own:\n")
	own, rest, ok := strings.Cut(after, "other:\n")

	if !found || !ok {
		t.Fatalf("log = %q, want the answers of the helper", log)
	}

	if !strings.Contains(own, launcher.MaskText) || !strings.Contains(own, "token") {
		t.Fatalf("answer for the host of the server = %q, want a token that the log masks", own)
	}

	other, socket, _ := strings.Cut(rest, "socket:")
	if strings.TrimSpace(other) != "{}" {
		t.Fatalf("answer for another host = %q, want {}", other)
	}

	if strings.TrimSpace(socket) != "set" {
		t.Fatalf("socket line = %q, want the variable DUSTPAN_HELPER_SOCKET set", socket)
	}
}

// linkHelper links the launcher binary src to a new file in dir with the name of
// the OpenTofu helper. The launcher binary starts as a helper under that name.
func linkHelper(t *testing.T, src, dir string) string {
	t.Helper()

	return linkAs(t, src, dir, launcher.HelperOpenTofu)
}

// linkAs links the launcher binary src to a new file named name in dir.
func linkAs(t *testing.T, src, dir, name string) string {
	t.Helper()

	dst := filepath.Join(dir, name)
	if err := os.Link(src, dst); err != nil {
		t.Fatalf("link the launcher as %s: %v", name, err)
	}

	return dst
}

// sharedDirMode is the mode of the directory that the step user and the test
// share.
const sharedDirMode os.FileMode = 0o777

// otherUserID is a third user: it is not the launcher and not the step user.
const otherUserID = 4000

// stepUserOnlyShim runs as the step user. It tells the test the path of the
// socket, copies the capability lines of its parent (the launcher), asks the
// helper for the token, and then waits for the test to end the step.
const stepUserOnlyShim = "#!/bin/sh\n" + answerShow + `sync=%[1]s
host="${DUSTPAN_SERVER_URL#*://}"
grep -E '^(CapPrm|CapEff|CapAmb|NoNewPrivs):' /proc/$PPID/status > "$sync/status"
"$HOME/.terraform.d/plugins/terraform-credentials-dustpan" get "$host" > "$sync/own"
echo "$DUSTPAN_HELPER_SOCKET" > "$sync/sock.tmp"
mv "$sync/sock.tmp" "$sync/sock"
while [ ! -e "$sync/done" ]; do sleep 0.1; done
` + writePlan

// launcherCaps is the value of CapPrm and CapEff of a launcher that holds
// CAP_SETUID (7) and CAP_SETGID (6) and nothing else.
const launcherCaps = "00000000000000c0"

// TestHelperPathStepUserOnly drives the real launcher binary as user 0 with
// exactly CAP_SETUID and CAP_SETGID, the step user 3000 and a third user 4000.
// A tool step as 3000 gets its token through the socket. A process as 4000 gets
// no answer from the socket path. The launcher keeps no ambient capability and
// has no new privileges. It skips when the host cannot give the capabilities.
//
// The row for a credential file waits for the server to fill the files of a
// profile: the launcher refuses a tool step whose assignment names a profile.
func TestHelperPathStepUserOnly(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the launcher runs steps on Linux only")
	}

	if os.Geteuid() != 0 {
		t.Skip("the step user test needs user 0 to set the step user")
	}

	if !onMemoryVolume() {
		t.Skip("the launcher needs " + memoryDir + " on tmpfs")
	}

	if _, err := exec.LookPath("setpriv"); err != nil {
		t.Skip("the test needs setpriv to drop the capabilities: " + err.Error())
	}

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			helperPathStepUserOnly(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

// helperPathStepUserOnly runs the launcher and checks the rows of the test.
func helperPathStepUserOnly(t *testing.T, env *e2e.Env) {
	t.Helper()

	c := claimAPhase(t, env)
	env.LogJobStepsOnFailure(t, e2e.Namespace, c.job, c.handoff)

	dirs := stepUserTree(t)

	// The step user and the test share this directory.
	sync := filepath.Join(filepath.Dir(dirs.work), "sync")
	if err := os.Mkdir(sync, 0o700); err != nil {
		t.Fatalf("make the sync directory: %v", err)
	}

	if err := os.Chmod(sync, sharedDirMode); err != nil {
		t.Fatalf("chmod the sync directory: %v", err)
	}

	helper := linkHelper(t, dirs.launcher, dirs.tools)

	writeShim(t, dirs.tools, strings.ReplaceAll(stepUserOnlyShim, "%[1]s", sync))

	if err := os.Chmod(filepath.Join(dirs.tools, "tofu"), executableMode); err != nil {
		t.Fatalf("chmod the shim: %v", err)
	}

	cmd, stderr := startStepUserCmd(t, env, dirs, c.handoff)

	socket := waitForSyncFile(t, sync, "sock")

	checkLauncherStatus(t, sync)
	checkSocketNode(t, strings.TrimSpace(socket))
	checkOtherUserGetsNothing(t, helper, strings.TrimSpace(socket), env.URL)

	if own := waitForSyncFile(t, sync, "own"); !strings.Contains(own, "token") {
		t.Fatal("the step user got no token through the socket")
	}

	if err := os.WriteFile(filepath.Join(sync, "done"), nil, 0o600); err != nil {
		t.Fatalf("write the done file: %v", err)
	}

	if code := waitLauncher(t, cmd); code != int(launcher.ExitOK) {
		t.Fatalf("the launcher ended with %d, want 0:\n%s", code, stderr.String())
	}
}

// startStepUserCmd starts the launcher through setpriv with only CAP_SETUID and
// CAP_SETGID, like startStepUserLauncher, and returns it without waiting.
func startStepUserCmd(t *testing.T, env *e2e.Env, dirs stepUserDirs, handoff string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()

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

	id := strconv.Itoa(stepUserID)
	stderr := &bytes.Buffer{}

	cmd := process(setpriv, []string{
		"--bounding-set=-all,+setuid,+setgid", "--inh-caps=-all", "--ambient-caps=-all", "--no-new-privs",
		"--groups=" + launcherGroup,
		dirs.launcher, "run", "--server", env.URL, "--handoff", "pipe",
		"--work-dir", dirs.work, "--secrets-dir", dirs.secrets,
		"--step-uid", id, "--step-gid", id,
	}, []string{"PATH=" + dirs.tools + string(os.PathListSeparator) + os.Getenv("PATH"), "SSL_CERT_FILE=" + env.CABundle()})
	cmd.ExtraFiles = []*os.File{r}
	cmd.Stderr = stderr

	err = cmd.Start()
	if closeErr := r.Close(); closeErr != nil {
		t.Errorf("close the read end: %v", closeErr)
	}

	if err != nil {
		t.Fatalf("start the launcher: %v", err)
	}

	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			if killErr := cmd.Process.Kill(); killErr != nil {
				t.Logf("kill the launcher: %v", killErr)
			}
		}
	})

	return cmd, stderr
}

// waitForSyncFile waits for the file name in dir that the step writes, and
// returns its content.
func waitForSyncFile(t *testing.T, dir, name string) string {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open the sync directory: %v", err)
	}

	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the sync directory: %v", closeErr)
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), launcherLimit)
	defer cancel()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	for {
		if data, readErr := root.ReadFile(name); readErr == nil && len(data) > 0 {
			return string(data)
		}

		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("the step did not write %s in %v", name, launcherLimit)
		}
	}
}

// checkLauncherStatus checks the capability lines that the step copied from
// the launcher: the permitted and effective sets hold CAP_SETUID and
// CAP_SETGID only, the ambient set is empty, and no new privileges.
func checkLauncherStatus(t *testing.T, sync string) {
	t.Helper()

	got := waitForSyncFile(t, sync, "status")

	for _, want := range []string{
		"CapPrm:\t" + launcherCaps, "CapEff:\t" + launcherCaps, "CapAmb:\t0000000000000000", "NoNewPrivs:\t1",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the status of the launcher = %q, want the line %q", got, want)
		}
	}
}

// checkSocketNode checks that the socket of the step is a socket with mode
// 0600 and the step user as its owner.
func checkSocketNode(t *testing.T, path string) {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("stat the socket: %v", err)
	}

	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o600 || owner.Uid != stepUserID {
		t.Fatalf("socket mode = %v, owner = %+v, want a socket with mode 0600 of user %d",
			info.Mode(), owner, stepUserID)
	}
}

// checkOtherUserGetsNothing runs the helper as the third user on the socket
// path of the step. The helper must fail, and its output holds no token.
func checkOtherUserGetsNothing(t *testing.T, helper, socket, serverURL string) {
	t.Helper()

	_, host, _ := strings.Cut(serverURL, "://")

	cmd := process(helper, []string{"get", host}, []string{"DUSTPAN_HELPER_SOCKET=" + socket})
	attr := new(syscall.SysProcAttr)
	attr.Credential = &syscall.Credential{Uid: otherUserID, Gid: otherUserID, Groups: nil, NoSetGroups: false}
	cmd.SysProcAttr = attr

	out, err := cmd.CombinedOutput()
	if err == nil || strings.Contains(string(out), "token") {
		t.Fatalf("the helper as user %d ended with %v and output %q, want a failure and no token",
			otherUserID, err, out)
	}
}
