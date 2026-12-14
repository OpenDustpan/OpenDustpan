package run

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// childEnv is the identity of a test: the step user 3000:3000 with the test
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
		user: &launcher.StepUser{UID: stepUID, GID: stepGID}, self: testOwner(t), exe: exe,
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
