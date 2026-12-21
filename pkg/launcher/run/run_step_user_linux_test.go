//go:build linux

package run_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestRunStepsAsAStepUser runs a real step as the step user 3000:3000 through
// the step child and checks the user of the process, the owner of the work
// directories, the runAs of the step end, and that the step root is gone.
func TestRunStepsAsAStepUser(t *testing.T) {
	t.Parallel()

	if os.Geteuid() != 0 {
		t.Skip("the test starts a process as another user: it needs user 0")
	}

	f := newFake(step("who", "id", "-u"), step("grp", "id", "-g"))
	rc := config(t, f)

	paths := stepUserDirs(t, rc.workDir)
	secrets, child := paths.secrets, paths.child

	rc.StepUser = &launcher.StepUser{UID: 3000, GID: 3001}
	rc.SecretsDir = secrets
	rc.Capabilities = func() (runner.CapabilitySets, error) { return runner.StepUserCapabilities(), nil }

	run.SetChildExe(rc.Config, child)

	wantExit(t, rc, launcher.ExitOK)

	if got := f.log("who"); !strings.HasSuffix(got, "3000\n") {
		t.Fatalf("log of who = %q, want the user 3000", got)
	}

	if got := f.log("grp"); !strings.HasSuffix(got, "3001\n") {
		t.Fatalf("log of grp = %q, want the group 3001", got)
	}

	if end := f.ends["who"]; string(end.RunAs) != `{"uid":3000,"gid":3001}` {
		t.Fatalf("end of who = %+v, want runAs 3000:3001", end)
	}

	entries, err := os.ReadDir(secrets)
	if err != nil || len(entries) != 1 || entries[0].Name() != "child" {
		t.Fatalf("memory volume = %v, %v, want the step root removed", entries, err)
	}
}

// TestARunRefusesWhenTheCapabilitiesChangeAfterTheStartCheck is the proof of
// the check before the first child. The launcher gives the right sets to the
// start check and a set with one more capability to each later read. The run
// must exit with the sandbox code and start no step. If the check before the
// first child is removed, the run starts the step and the test fails.
func TestARunRefusesWhenTheCapabilitiesChangeAfterTheStartCheck(t *testing.T) {
	t.Parallel()

	if os.Geteuid() != 0 {
		t.Skip("the test starts a process as another user: it needs user 0")
	}

	f := newFake(step("who", "id", "-u"))
	rc := config(t, f)

	paths := stepUserDirs(t, rc.workDir)

	rc.StepUser = &launcher.StepUser{UID: 3000, GID: 3001}
	rc.SecretsDir = paths.secrets

	var reads atomic.Int32

	rc.Capabilities = func() (runner.CapabilitySets, error) {
		sets := runner.StepUserCapabilities()
		if reads.Add(1) > 1 {
			// Capability 21 is CAP_SYS_ADMIN.
			sets.Permitted |= 1 << 21
		}

		return sets, nil
	}

	run.SetChildExe(rc.Config, paths.child)

	wantExit(t, rc, launcher.ExitSandbox)

	if got := f.log("who"); got != "" {
		t.Fatalf("log of who = %q, want no step to start", got)
	}

	if n := reads.Load(); n != 2 {
		t.Fatalf("capability reads = %d, want 2: the start check and the check before the first child", n)
	}
}

// TestARunRefusesWhenTheSecondCapabilityReadFails is the proof of the error
// check of the read before the first child. The launcher gives the right sets
// to each read, and an error to the second read. The sets are valid, so only
// the error refuses the run. The run must exit with the sandbox code and start
// no step. If the error check is removed, the run starts the step and the test
// fails.
func TestARunRefusesWhenTheSecondCapabilityReadFails(t *testing.T) {
	t.Parallel()

	if os.Geteuid() != 0 {
		t.Skip("the test starts a process as another user: it needs user 0")
	}

	f := newFake(step("who", "id", "-u"))
	rc := config(t, f)

	paths := stepUserDirs(t, rc.workDir)

	rc.StepUser = &launcher.StepUser{UID: 3000, GID: 3001}
	rc.SecretsDir = paths.secrets

	var reads atomic.Int32

	rc.Capabilities = func() (runner.CapabilitySets, error) {
		sets := runner.StepUserCapabilities()
		if reads.Add(1) > 1 {
			return sets, errCapabilityRead
		}

		return sets, nil
	}

	run.SetChildExe(rc.Config, paths.child)

	wantExit(t, rc, launcher.ExitSandbox)

	if got := f.log("who"); got != "" {
		t.Fatalf("log of who = %q, want no step to start", got)
	}

	if n := reads.Load(); n != 2 {
		t.Fatalf("capability reads = %d, want 2: the start check and the check before the first child", n)
	}
}

// errCapabilityRead is the error of a failed read of the capability sets.
var errCapabilityRead = errors.New("the capability read failed in the test")

// stepUserDirs makes the directories that a step user needs, and returns the
// memory volume directory and the step child program in it.
func stepUserDirs(t *testing.T, workDir string) stepUserPaths {
	t.Helper()

	secrets := t.TempDir()

	for _, d := range []string{filepath.Dir(workDir), filepath.Dir(secrets), secrets} {
		if err := syscall.Chmod(d, 0o711); err != nil {
			t.Fatalf("chmod %s: %v", d, err)
		}
	}

	if err := syscall.Chmod(workDir, 0o777); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}

	child := filepath.Join(secrets, "child")
	if err = os.Link(self, child); err != nil {
		t.Skipf("the test binary cannot be linked: %v", err)
	}

	return stepUserPaths{secrets: secrets, child: child}
}

// stepUserPaths are the memory volume directory and the step child program.
type stepUserPaths struct {
	secrets, child string
}

// Bodies of the operation remove in the recording child.
const (
	removeBody     = `/bin/rm -rf -- "$2/$3"`
	removeFailBody = "echo 'remove refused' >&2; exit 1"
)

// recorder is a fake step child in the memory volume directory and the file
// of its calls.
type recorder struct {
	child, calls string
}

// newRecorder writes a fake step child. It appends one line to the call file
// for each call: the user and the group that the child runs as, the operation
// and the last parts of its arguments. The operation bind fails, because a
// shell script cannot send a descriptor. The operation remove runs removeBody.
func newRecorder(t *testing.T, secrets, removeBody string) recorder {
	t.Helper()

	dir := t.TempDir()
	if err := syscall.Chmod(dir, 0o711); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	rec := recorder{child: filepath.Join(secrets, "recorder"), calls: filepath.Join(dir, "calls")}

	script := fmt.Sprintf(`#!/bin/sh
rec='%s'
[ "$1" = probe ] && exit 0
echo "$(/usr/bin/id -u):$(/usr/bin/id -g) $1 ${2##*/} $3 $4" >> "$rec"
case "$1" in
mkdir) umask 077; /bin/mkdir -- "$2/$3";;
write) umask 077; /bin/cat > "$2/$3/$4";;
bind) exit 1;;
group) ;;
remove) %s;;
*) exit 1;;
esac
`, rec.calls, removeBody)

	// The step user appends to the call file of the test.
	for path, file := range map[string]struct {
		content string
		mode    uint32
	}{rec.calls: {"", 0o666}, rec.child: {script, 0o755}} {
		if err := os.WriteFile(path, []byte(file.content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}

		if err := syscall.Chmod(path, file.mode); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}

	waitExecutable(t, rec.child)

	return rec
}

// waitExecutable runs the probe call of the child until no forked process of
// another test holds its write descriptor (ETXTBSY).
func waitExecutable(t *testing.T, child string) {
	t.Helper()

	for range 100 {
		err := exec.CommandContext(t.Context(), child, "probe").Run()
		if !errors.Is(err, syscall.ETXTBSY) {
			if err != nil {
				t.Fatalf("probe the child: %v", err)
			}

			return
		}

		timer := time.NewTimer(10 * time.Millisecond)

		select {
		case <-timer.C:
		case <-t.Context().Done():
			timer.Stop()
			t.Fatalf("probe the child: %v", t.Context().Err())
		}
	}

	t.Fatal("the child stays busy")
}

// lines returns the calls of the child.
func (r recorder) lines(t *testing.T) []string {
	t.Helper()

	root, err := os.OpenRoot(filepath.Dir(r.calls))
	if err != nil {
		t.Fatalf("open the call directory: %v", err)
	}

	data, err := root.ReadFile(filepath.Base(r.calls))
	if cerr := root.Close(); err == nil {
		err = cerr
	}

	if err != nil {
		t.Fatalf("read the call file: %v", err)
	}

	var out []string

	for l := range strings.SplitSeq(string(data), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}

	return out
}

// has reports whether a call line has the prefix.
func has(lines []string, prefix string) bool {
	return slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, prefix) })
}

// stepUserRun returns the configuration of a run with a step user and a
// recording child. Only user 0 can run it.
func stepUserRun(t *testing.T, f *fakeServer, removeBody string) (runConfig, recorder) {
	t.Helper()

	if os.Geteuid() != 0 {
		t.Skip("the test starts a process as another user: it needs user 0")
	}

	rc := config(t, f)
	paths := stepUserDirs(t, rc.workDir)
	rec := newRecorder(t, paths.secrets, removeBody)

	rc.StepUser = &launcher.StepUser{UID: 3000, GID: 3001}
	rc.SecretsDir = paths.secrets
	rc.Capabilities = func() (runner.CapabilitySets, error) { return runner.StepUserCapabilities(), nil }

	run.SetChildExe(rc.Config, rec.child)

	return rc, rec
}

// credentialFile answers the credentials request with one file.
func credentialFile(string) *session.Response {
	return answer(200, &protocol.CredentialsResponse{
		Token: stubBearer(), ExpiresAt: credentialExpiry(), Git: nil,
		Files: []protocol.CredentialFile{
			{Name: "aws", Content: []byte("aws-secret-0123456789"), PathVariable: "AWS_SHARED_CREDENTIALS_FILE"},
		},
	})
}

// TestHelperActionsRunInChild proves that the directory profile, each
// credential file, the socket and the removal of the directory of a tool step
// run each in its own child with the step credential, and that the launcher
// makes no fchown. A run with no step user starts no child. A launcher without
// CAP_SETUID in its effective set exits with the sandbox code and starts no
// child.
//
// Removal test: make the directory profile in the launcher process, and the
// call "mkdir s-0 profile" is missing.
func TestHelperActionsRunInChild(t *testing.T) {
	t.Parallel()

	t.Run("a step user", func(t *testing.T) { t.Parallel(); helperCallsOfAStepUser(t) })
	t.Run("no step user", func(t *testing.T) { t.Parallel(); helperCallsWithNoStepUser(t) })
	t.Run("no CAP_SETUID", func(t *testing.T) { t.Parallel(); helperCallsWithNoCapability(t) })
}

// helperCallsOfAStepUser checks the calls of the child for a tool step.
func helperCallsOfAStepUser(t *testing.T) {
	t.Helper()

	f := newFake(toolStep("true"))
	f.credentials = credentialFile
	rc, rec := stepUserRun(t, f, removeBody)

	run.Run(t.Context(), rc.Config)

	got := rec.lines(t)

	for _, want := range []string{
		"3000:3001 mkdir s-0 profile", "3000:3001 write s-0 profile aws", "3000:3001 bind s-0 helper.sock",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("calls = %q, want %q", got, want)
		}
	}

	if !has(got, "3000:3001 remove ") {
		t.Errorf("calls = %q, want the removal in a child", got)
	}

	for _, l := range got {
		if !strings.HasPrefix(l, "3000:3001 ") || strings.Contains(l, "chown") {
			t.Errorf("call %q does not run with the step credential, or changes an owner", l)
		}
	}
}

// helperCallsWithNoStepUser checks that a run with no step user starts no
// child.
func helperCallsWithNoStepUser(t *testing.T) {
	t.Helper()

	f := newFake(toolStep("true"))
	f.credentials = credentialFile
	rc := config(t, f)

	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	child := filepath.Join(dir, "child")

	if err := os.WriteFile(child, []byte("#!/bin/sh\necho \"$@\" >> '"+calls+"'\n"), 0o600); err != nil {
		t.Fatalf("write the child: %v", err)
	}

	run.SetChildExe(rc.Config, child)
	wantExit(t, rc, launcher.ExitOK)

	if _, err := os.Stat(calls); err == nil {
		t.Fatal("a run with no step user started a child")
	}
}

// helperCallsWithNoCapability checks the refusal of a launcher without
// CAP_SETUID.
func helperCallsWithNoCapability(t *testing.T) {
	t.Helper()

	f := newFake(toolStep("true"))
	f.credentials = credentialFile
	rc, rec := stepUserRun(t, f, removeBody)

	rc.Capabilities = func() (runner.CapabilitySets, error) {
		sets := runner.StepUserCapabilities()
		sets.Effective &^= uint64(1) << runner.CapSetuid

		return sets, nil
	}

	wantExit(t, rc, launcher.ExitSandbox)

	if got := rec.lines(t); len(got) != 0 {
		t.Fatalf("calls = %q, want no child", got)
	}

	if !strings.Contains(rc.messages.String(), "capability CAP_SETUID is missing from the effective set.") {
		t.Fatalf("messages = %q, want the reason of the missing capability", rc.messages.String())
	}
}

// TestStepDirRemovedByChild proves that, with a step user, the removal of the
// directory of a tool step runs in a child with the step credential and
// removes the socket and the files. A real child runs the first row. In the
// second row the child removal fails: no later step starts, and the reason is
// the one text of ErrStepDirRemove.
//
// Removal test: ignore the error of the removal in the step loop, and the
// reason of the phase is not the removal.
func TestStepDirRemovedByChild(t *testing.T) {
	t.Parallel()

	t.Run("the child removes the directory", func(t *testing.T) {
		t.Parallel()

		f := newFake(toolStep(`test -S "$DUSTPAN_HELPER_SOCKET" && echo "socket as $(id -u)"`))
		rc, _ := stepUserRun(t, f, removeBody)

		child := filepath.Join(rc.SecretsDir, "child")
		if err := os.Link(os.Args[0], child); err != nil {
			t.Skipf("the test binary cannot be linked: %v", err)
		}

		run.SetChildExe(rc.Config, child)
		wantExit(t, rc, launcher.ExitOK)

		if got := f.log("tool"); !strings.HasSuffix(got, "socket as 3000\n") {
			t.Fatalf("log = %q, want the socket of the step user", got)
		}

		entries, err := os.ReadDir(rc.SecretsDir)
		if err != nil || len(entries) != 2 {
			t.Fatalf("memory volume = %v, %v, want the two children and no socket and no file left", entries, err)
		}
	})

	t.Run("the child removal fails", func(t *testing.T) {
		t.Parallel()

		f := newFake(step("first", "true"), step("second", "sh", "-c", "echo ran"))
		rc, rec := stepUserRun(t, f, removeFailBody)

		wantExit(t, rc, launcher.ExitSandbox)

		if got := f.log("second"); strings.Contains(got, "ran") {
			t.Fatalf("log of the second step = %q, want no process", got)
		}

		if f.finish == nil || f.finish.Succeeded || !strings.Contains(f.finish.Message, run.ErrStepDirRemove.Error()) {
			t.Fatalf("finish = %+v, want the failure %q", f.finish, run.ErrStepDirRemove.Error())
		}

		got := rec.lines(t)
		noSecond := !slices.ContainsFunc(got, func(l string) bool { return strings.HasSuffix(l, " s-1") })

		if !has(got, "3000:3001 remove ") || !noSecond {
			t.Fatalf("calls = %q, want the removal in a child and no directory for the second step", got)
		}
	})
}

// planChildRun returns a run with the step user 3000:3001 and the real step
// child.
func planChildRun(t *testing.T, f *fakeServer) runConfig {
	t.Helper()

	if os.Geteuid() != 0 {
		t.Skip("the test starts a process as another user: it needs user 0")
	}

	rc := config(t, f)
	paths := stepUserDirs(t, rc.workDir)

	rc.StepUser = &launcher.StepUser{UID: 3000, GID: 3001}
	rc.SecretsDir = paths.secrets
	rc.Capabilities = func() (runner.CapabilitySets, error) { return runner.StepUserCapabilities(), nil }

	run.SetChildExe(rc.Config, paths.child)

	return rc
}

// TestTheStepUserOwnsThePlanOfAnApplyPhase checks that the step child writes
// the plan file: the step user owns it and its new directory.
func TestTheStepUserOwnsThePlanOfAnApplyPhase(t *testing.T) {
	t.Parallel()

	f := applyFake(planStep("test -s dir/tfplan && test -O dir/tfplan"), applyPart(planText, "dir/tfplan"))
	rc := planChildRun(t, f)
	wantExit(t, rc, launcher.ExitOK)

	if f.finish == nil || !f.finish.Succeeded {
		t.Fatalf("finish = %+v, want success; messages %s", f.finish, rc.messages.String())
	}

	for name, mode := range map[string]os.FileMode{"dir": os.ModeDir | 0o700, "dir/tfplan": 0o600} {
		info, err := os.Lstat(checkoutFile(rc, name))
		if err != nil || info.Mode() != mode {
			t.Fatalf("%s = %v, %v, want mode %v", name, info, err, mode)
		}

		if owner, ok := info.Sys().(*syscall.Stat_t); !ok || owner.Uid != 3000 || owner.Gid != 3001 {
			t.Fatalf("owner of %s = %+v, want 3000:3001", name, info.Sys())
		}
	}

	wantNoPlanText(t, f, rc)
}

// TestTheLauncherStoresThePlanOfAStepUser checks that the step child reads the
// output that the step user wrote.
func TestTheLauncherStoresThePlanOfAStepUser(t *testing.T) {
	t.Parallel()

	f := newFake(planStep("umask 077; printf %s '"+planText+"' > tfplan", applyOutput("tfplan")))
	rc := planChildRun(t, f)
	wantExit(t, rc, launcher.ExitOK)

	if f.finish == nil || !f.finish.Succeeded || f.plan.staged["plan-apply"] != planText {
		t.Fatalf("finish = %+v, parts = %q; messages %s", f.finish, f.plan.staged, rc.messages.String())
	}

	wantNoPlanText(t, f, rc)
}

// TestAStepUserStoresNoFileOfAnotherUser checks that the read runs as the step
// user. The launcher runs as user 0, which can read each file, so a step must
// not make the launcher send a file that the step cannot read.
func TestAStepUserStoresNoFileOfAnotherUser(t *testing.T) {
	t.Parallel()

	f := newFake(planStep("true", applyOutput("tfplan")))
	rc := planChildRun(t, f)
	f.begin = func(string) *session.Response {
		if err := os.WriteFile(checkoutFile(rc, "tfplan"), []byte(planText), 0o600); err != nil {
			t.Errorf("write: %v", err)
		}

		return nil
	}

	wantExit(t, rc, launcher.ExitOK)
	wantFailedPhase(t, f, rc, "could not read the output plan-apply")

	if len(f.plan.calls) != 0 {
		t.Fatalf("plan calls = %v, want none", f.plan.calls)
	}
}
