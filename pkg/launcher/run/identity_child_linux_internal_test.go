//go:build linux

package run

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// childID is the identity of a test: the step user 3000:3000 with the test
// binary as the step child.
type childEnv struct {
	id   stepIdentity
	base string
	// stepRoot has the mode 1733, as the step root of the launcher.
	stepRoot string
}

// newChildEnv makes the directories that the child needs, owned as the launcher
// would own them. It skips the test when the test process cannot start a
// process as another user.
func newChildEnv(t *testing.T) childEnv {
	t.Helper()

	if os.Geteuid() != 0 {
		t.Skip("the test starts a process as another user: it needs user 0")
	}

	base := t.TempDir()

	// The step user searches the temporary directory and its parent.
	for _, dir := range []string{base, filepath.Dir(base)} {
		if err := syscall.Chmod(dir, 0o711); err != nil {
			t.Fatalf("chmod: %v", err)
		}
	}

	exe := copyExe(t, base)
	root := filepath.Join(base, "steps")

	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := syscall.Chmod(root, syscall.S_ISVTX|0o733); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	id := stepIdentity{
		user: &launcher.StepUser{UID: stepUID, GID: stepGID}, self: launcher.Owner{UID: 0, GID: 0}, exe: exe,
	}

	return childEnv{id: id, base: base, stepRoot: root}
}

// copyExe links the test binary into dir, so that the step user can run it. A
// link has no open write descriptor, so a parallel fork cannot hold the file
// busy (ETXTBSY). The binary is owned by user 0 with mode 0755 from the build.
func copyExe(t *testing.T, dir string) string {
	t.Helper()

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}

	path := filepath.Join(dir, "child")
	if err = os.Link(self, path); err != nil {
		t.Skipf("the test binary cannot be linked into %s: %v", dir, err)
	}

	return path
}

// owner returns the owner and the mode of the entry.
func owner(t *testing.T, path string) (uint32, os.FileMode) {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat %s: %v", path, err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("no stat of %s", path)
	}

	return st.Uid, info.Mode()
}

// stepDirOf makes the step root handle and the directory s-0 through the child.
func stepDirOf(t *testing.T, e childEnv) (*os.Root, string) {
	t.Helper()

	root, err := os.OpenRoot(e.stepRoot)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() { closeRoot(root) })

	if err = e.id.mkdir(context.Background(), root, "s-0"); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	return root, filepath.Join(e.stepRoot, "s-0")
}

// TestStepIdentityMkdirAndRemove checks mkdir and remove through a real child
// with the credential of the step user, in a step root with mode 1733.
func TestStepIdentityMkdirAndRemove(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	ctx := context.Background()
	root, sdir := stepDirOf(t, e)

	if uid, mode := owner(t, sdir); uid != stepUID || mode.Perm() != 0o700 {
		t.Fatalf("s-0 = owner %d, mode %v, want the step user and 0700", uid, mode)
	}

	if err := e.id.mkdir(ctx, root, "s-0"); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("a second mkdir = %v, want ErrStepOwner: the directory exists", err)
	}

	if err := e.id.mkdirProfile(ctx, sdir); err != nil {
		t.Fatalf("mkdirProfile: %v", err)
	}

	if err := e.id.remove(ctx, root, "s-0"); err != nil {
		t.Fatalf("remove: %v", err)
	}

	if _, err := os.Lstat(sdir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("s-0 after the remove = %v, want it gone", err)
	}
}

// TestStepIdentityWriteProfile checks the write of a profile file through a
// real child: owner, mode, and no write over a file.
func TestStepIdentityWriteProfile(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	ctx := context.Background()
	_, sdir := stepDirOf(t, e)

	if err := e.id.mkdirProfile(ctx, sdir); err != nil {
		t.Fatalf("mkdirProfile: %v", err)
	}

	if err := e.id.writeProfile(ctx, sdir, "token", strings.NewReader("secret")); err != nil {
		t.Fatalf("writeProfile: %v", err)
	}

	if uid, mode := owner(t, filepath.Join(sdir, "profile", "token")); uid != stepUID || mode.Perm() != 0o600 {
		t.Fatalf("token = owner %d, mode %v, want the step user and 0600", uid, mode)
	}

	if err := e.id.writeProfile(ctx, sdir, "token", strings.NewReader("other")); err == nil {
		t.Fatal("a second write over the file passed, want a refusal")
	}
}

// TestStepIdentityBindHelper checks the bind through a real child: the node,
// the checked listener, and the failure of a second bind.
func TestStepIdentityBindHelper(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	ctx := context.Background()
	_, sdir := stepDirOf(t, e)

	ln, err := e.id.bindHelper(ctx, sdir)
	if err != nil {
		t.Fatalf("bindHelper: %v", err)
	}

	uid, mode := owner(t, filepath.Join(sdir, "helper.sock"))
	if uid != stepUID || mode.Perm() != 0o600 || mode.Type() != os.ModeSocket {
		t.Fatalf("helper.sock = owner %d, mode %v, want a socket of the step user with 0600", uid, mode)
	}

	if err = ln.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if _, err = e.id.bindHelper(ctx, sdir); !errors.Is(err, ErrHelperSocket) {
		t.Fatalf("a second bind = %v, want ErrHelperSocket: EADDRINUSE", err)
	}
}

// TestStepIdentitySignalGroup checks that the child signals the group of a
// process of the step user, and that an empty group is success.
func TestStepIdentitySignalGroup(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	ctx := context.Background()

	attr := sysProcAttr()
	attr.Credential = e.id.credential()

	cmd := exec.CommandContext(t.Context(), "sleep", "30")
	cmd.SysProcAttr = attr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}

	pgid := cmd.Process.Pid

	if err := e.id.signalGroup(ctx, pgid, syscall.SIGKILL); err != nil {
		t.Fatalf("signalGroup: %v", err)
	}

	if err := cmd.Wait(); err == nil {
		t.Fatal("the process ended with no error, want a kill")
	}

	// The group is empty now: ESRCH is success.
	if err := e.id.signalGroup(ctx, pgid, syscall.SIGKILL); err != nil {
		t.Fatalf("signalGroup of an empty group: %v", err)
	}
}

// TestStepIdentityStepDir checks the read of the working directory of a step
// through the child.
func TestStepIdentityStepDir(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	ctx := context.Background()

	checkout := filepath.Join(e.base, "checkout")
	if err := os.MkdirAll(filepath.Join(checkout, "sub"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	for _, p := range []string{checkout, filepath.Join(checkout, "sub")} {
		if err := os.Chown(p, stepUID, stepGID); err != nil {
			t.Fatalf("chown: %v", err)
		}
	}

	if err := os.Symlink(e.base, filepath.Join(checkout, "out")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	got, err := e.id.stepDir(ctx, checkout, "sub")
	if err != nil || got != filepath.Join(checkout, "sub") {
		t.Fatalf("stepDir = %q, %v, want the directory", got, err)
	}

	for _, dir := range []string{"../x", "/etc", "out", "missing"} {
		if _, err = e.id.stepDir(ctx, checkout, dir); !errors.Is(err, ErrStepChild) {
			t.Fatalf("stepDir(%q) = %v, want ErrStepChild", dir, err)
		}
	}
}

// TestStepDirName checks the name of the directory of a step and the cap of the
// index.
func TestStepDirName(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		index int
		want  string
		ok    bool
	}{
		{0, "s-0", true},
		{9999, "s-9999", true},
		{launcher.MaxStepIndex + 1, "", false},
		{-1, "", false},
	} {
		got, err := stepDirName(tt.index)
		if (err == nil) != tt.ok || got != tt.want || (!tt.ok && !errors.Is(err, ErrStepOwner)) {
			t.Fatalf("stepDirName(%d) = %q, %v, want %q and ok = %v", tt.index, got, err, tt.want, tt.ok)
		}
	}
}
