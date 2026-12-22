//go:build linux

package run

import (
	"context"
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

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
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

// stepDirOf makes the step root handle and the directory s-0 through the child.
func stepDirOf(t *testing.T, e childEnv) (*os.Root, string) {
	t.Helper()

	root, err := os.OpenRoot(e.stepRoot)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() { closeRoot(root) })

	if err = e.id.mkdir(root, "s-0"); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	return root, filepath.Join(e.stepRoot, "s-0")
}

// TestStepIdentityMkdirAndRemove checks mkdir and remove through a real child
// with the credential of the step user, in a step root with mode 1733.
func TestStepIdentityMkdirAndRemove(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	root, sdir := stepDirOf(t, e)

	if uid, mode := owner(t, sdir); uid != stepUID || mode.Perm() != 0o700 {
		t.Fatalf("s-0 = owner %d, mode %v, want the step user and 0700", uid, mode)
	}

	if err := e.id.mkdir(root, "s-0"); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("a second mkdir = %v, want ErrStepOwner: the directory exists", err)
	}

	if err := e.id.mkdirProfile(sdir); err != nil {
		t.Fatalf("mkdirProfile: %v", err)
	}

	if err := e.id.remove(root, "s-0"); err != nil {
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
	_, sdir := stepDirOf(t, e)

	if err := e.id.mkdirProfile(sdir); err != nil {
		t.Fatalf("mkdirProfile: %v", err)
	}

	if err := e.id.writeProfile(sdir, "token", strings.NewReader("secret")); err != nil {
		t.Fatalf("writeProfile: %v", err)
	}

	if uid, mode := owner(t, filepath.Join(sdir, "profile", "token")); uid != stepUID || mode.Perm() != 0o600 {
		t.Fatalf("token = owner %d, mode %v, want the step user and 0600", uid, mode)
	}

	if err := e.id.writeProfile(sdir, "token", strings.NewReader("other")); err == nil {
		t.Fatal("a second write over the file passed, want a refusal")
	}
}

// TestStepIdentityOpenTofuFiles checks the files of OpenTofu through a real
// child: the step user owns the configuration and the link, and the link names
// the program of the child.
func TestStepIdentityOpenTofuFiles(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	root, sdir := stepDirOf(t, e)

	if err := e.id.mkdir(root, "home"); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}

	home := filepath.Join(e.stepRoot, "home")

	path, err := e.id.openTofuFiles(sdir, home)
	if err != nil || path != filepath.Join(sdir, launcher.FileOpenTofuConfig) {
		t.Fatalf("openTofuFiles = %q, %v, want the configuration in the step directory", path, err)
	}

	if uid, mode := owner(t, path); uid != stepUID || mode != 0o600 {
		t.Fatalf("configuration = owner %d, mode %v, want the step user and 0600", uid, mode)
	}

	link := filepath.Join(home, ".terraform.d", "plugins", launcher.HelperOpenTofu)
	if uid, _ := owner(t, link); uid != stepUID {
		t.Fatalf("link = owner %d, want the step user", uid)
	}

	if target, lerr := os.Readlink(link); lerr != nil || target != e.id.exe {
		t.Fatalf("link = %q, %v, want %q", target, lerr, e.id.exe)
	}
}

// TestStepIdentityPulumiFiles checks the files of Pulumi through a real child:
// the step user owns each one, and the plugin directory is in the home.
func TestStepIdentityPulumiFiles(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	root, sdir := stepDirOf(t, e)

	if err := e.id.mkdir(root, "home"); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}

	home := filepath.Join(e.stepRoot, "home")

	path, err := e.id.pulumiFiles(sdir, home, "https://dustpan.example", "job-token")
	if err != nil || path != filepath.Join(sdir, launcher.DirPulumiHome) {
		t.Fatalf("pulumiFiles = %q, %v, want the Pulumi home in the step directory", path, err)
	}

	if uid, mode := owner(t, path); uid != stepUID || mode != os.ModeDir|0o700 {
		t.Fatalf("Pulumi home = owner %d, mode %v, want the step user and 0700", uid, mode)
	}

	if uid, mode := owner(t, filepath.Join(path, "credentials.json")); uid != stepUID || mode != 0o600 {
		t.Fatalf("credentials.json = owner %d, mode %v, want the step user and 0600", uid, mode)
	}

	cache := filepath.Join(home, ".pulumi", "plugins")
	if target, lerr := os.Readlink(filepath.Join(path, "plugins")); lerr != nil || target != cache {
		t.Fatalf("plugins = %q, %v, want a link to %q", target, lerr, cache)
	}
}

// TestStepIdentityRemovesLockedDirectories checks that the files of a step go
// also when the step took its own permission on their directories away. The
// credentials of the step would stay otherwise.
//
// Removal test: remove openLocked from removeEntry, or the walk from RemoveAll.
func TestStepIdentityRemovesLockedDirectories(t *testing.T) {
	t.Parallel()

	for _, mode := range []uint32{0o500, 0} {
		for _, locked := range []string{"s-0", "s-0/pulumi-home", "s-0/pulumi-home/deep/er"} {
			t.Run(fmt.Sprintf("%s %o", locked, mode), func(t *testing.T) {
				t.Parallel()

				e := newChildEnv(t)
				root, sdir := stepDirOf(t, e)

				lockedTree(t, sdir, filepath.Join(e.stepRoot, locked), mode)

				if err := e.id.remove(root, "s-0"); err != nil {
					t.Fatalf("remove = %v, want nil", err)
				}

				if _, err := os.Lstat(sdir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the step directory = %v, want it gone", err)
				}
			})
		}
	}
}

// lockedTree makes directories of the step user in sdir with a file in each,
// and gives the directory locked the mode.
func lockedTree(t *testing.T, sdir, locked string, mode uint32) {
	t.Helper()

	dirs := []string{
		filepath.Join(sdir, "pulumi-home"), filepath.Join(sdir, "pulumi-home", "deep"),
		filepath.Join(sdir, "pulumi-home", "deep", "er"),
	}

	for _, dir := range dirs {
		err := errors.Join(
			os.Mkdir(dir, 0o700), os.WriteFile(filepath.Join(dir, "key"), []byte("x"), 0o600),
			os.Chown(dir, stepUID, stepGID),
		)
		if err != nil {
			t.Fatalf("prepare: %v", err)
		}
	}

	if err := syscall.Chmod(locked, mode); err != nil {
		t.Fatalf("chmod: %v", err)
	}
}

// TestStepIdentityRefusesAMovedDirectory checks that a home and a step directory
// that a step moved and replaced with a link are refused.
//
// Removal test: open the directories with openRoot.
func TestStepIdentityRefusesAMovedDirectory(t *testing.T) {
	t.Parallel()

	for _, moved := range []string{"home", "s-0"} {
		t.Run(moved, func(t *testing.T) {
			t.Parallel()

			e := newChildEnv(t)
			root, sdir := stepDirOf(t, e)

			if err := e.id.mkdir(root, "home"); err != nil {
				t.Fatalf("mkdir home: %v", err)
			}

			from, to := filepath.Join(e.stepRoot, moved), filepath.Join(e.stepRoot, "moved")
			if err := errors.Join(os.Rename(from, to), os.Symlink(to, from)); err != nil {
				t.Fatalf("move: %v", err)
			}

			_, err := e.id.pulumiFiles(sdir, filepath.Join(e.stepRoot, "home"), "https://dustpan.example", "job-token")
			if err == nil {
				t.Fatal("pulumiFiles accepts a link")
			}

			if left, rerr := os.ReadDir(to); rerr != nil || len(left) != 0 {
				t.Fatalf("the moved directory = %v, %v, want it empty", left, rerr)
			}
		})
	}
}

// TestStepIdentityChildChecksEntries checks that the second child refuses an
// entry of another user, and an entry of another type.
//
// Removal test: remove the call of checkByChild from checkStepFile. The same
// call in mkdirStep guards only a swap between two children, and no test makes
// that swap.
func TestStepIdentityChildChecksEntries(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	_, sdir := stepDirOf(t, e)

	if err := os.MkdirAll(filepath.Join(sdir, "profile"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := e.id.checkByChild(sdir, "profile"); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("a directory of the launcher user = %v, want ErrStepOwner", err)
	}

	if err := os.Chown(filepath.Join(sdir, "profile"), stepUID, 0); err != nil {
		t.Fatalf("chown: %v", err)
	}

	if err := e.id.checkByChild(sdir, "profile"); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("a directory of another group = %v, want ErrStepOwner", err)
	}

	if err := os.Chown(filepath.Join(sdir, "profile"), stepUID, stepGID); err != nil {
		t.Fatalf("chown: %v", err)
	}

	if err := e.id.checkByChild(sdir, "profile"); err != nil {
		t.Fatalf("a directory of the step user = %v, want nil", err)
	}

	if err := os.WriteFile(filepath.Join(sdir, "profile", "key"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := e.id.checkStepFile(sdir, "profile", "key"); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("a file of the launcher user = %v, want ErrStepOwner", err)
	}
}

// capsVar tells the test binary that it runs with the capabilities of a
// launcher.
const capsVar = "RUN_TEST_LAUNCHER_CAPS"

// TestStepFilesWithLauncherCapabilities makes the files of each kind of step in
// a process that holds only CAP_SETUID and CAP_SETGID, as the launcher does.
// Such a process cannot open the directory of the step user. A test as root
// with all capabilities does not show that.
//
// Removal test: open the directory of the step in the launcher in mkdirStep.
func TestStepFilesWithLauncherCapabilities(t *testing.T) {
	t.Parallel()

	if os.Getenv(capsVar) != "" {
		makeStepFiles(t)

		return
	}

	setpriv, err := exec.LookPath("setpriv")
	if err != nil {
		t.Skip("the test needs setpriv to drop the capabilities: " + err.Error())
	}

	if os.Geteuid() != 0 {
		t.Skip("the test needs user 0 to start a process of another user")
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("executable: %v", err)
	}

	cmd := &exec.Cmd{
		Path: setpriv,
		Args: []string{
			setpriv, "--bounding-set=-all,+setuid,+setgid", "--inh-caps=-all", "--ambient-caps=-all", "--no-new-privs",
			self, "-test.run=^TestStepFilesWithLauncherCapabilities$", "-test.v", "-test.timeout=1m",
		},
		Env: []string{capsVar + "=1", "TMPDIR=" + os.TempDir(), "PATH=" + os.Getenv("PATH")}, Dir: "",
		Stdin: nil, Stdout: nil, Stderr: nil, ExtraFiles: nil, SysProcAttr: nil, Process: nil, ProcessState: nil,
		Err: nil, Cancel: nil, WaitDelay: 0,
	}

	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestStepFilesWithLauncherCapabilities") {
		t.Fatalf("with the capabilities of a launcher: %v\n%s", err, out)
	}
}

func makeStepFiles(t *testing.T) {
	t.Helper()

	e := newChildEnv(t)
	root, sdir := stepDirOf(t, e)

	if err := e.id.mkdir(root, "home"); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}

	home := filepath.Join(e.stepRoot, "home")
	files := []protocol.CredentialFile{
		{Name: "aws", PathVariable: "AWS_SHARED_CREDENTIALS_FILE", Content: []byte("x")},
	}

	if _, err := writeProfileFiles(files, e.id, sdir); err != nil {
		t.Errorf("profile files: %v", err)
	}

	if _, err := e.id.openTofuFiles(sdir, home); err != nil {
		t.Errorf("OpenTofu files: %v", err)
	}

	if _, err := e.id.pulumiFiles(sdir, home, "https://dustpan.example", "job-token"); err != nil {
		t.Errorf("Pulumi files: %v", err)
	}

	if _, err := e.id.writeProfileValues(sdir, []byte(`{"a":1}`)); err != nil {
		t.Errorf("profile values: %v", err)
	}

	for _, name := range []string{"s-0", "home"} {
		if err := e.id.remove(root, name); err != nil {
			t.Errorf("remove %s: %v", name, err)
		}
	}
}

// replaceable is an identity whose launcher binary is alone in the directory
// dir, and the home of the steps.
type replaceable struct {
	id        stepIdentity
	dir, home string
}

// replaceableLauncher returns a replaceable. The link works before a test
// changes dir.
func replaceableLauncher(t *testing.T) replaceable {
	t.Helper()

	e := newChildEnv(t)
	root, _ := stepDirOf(t, e)
	dir, home := filepath.Join(e.base, "bin"), filepath.Join(e.stepRoot, "home")

	if err := errors.Join(os.Mkdir(dir, 0o700), syscall.Chmod(dir, 0o711)); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	e.id.exe = copyExe(t, dir)

	if err := e.id.mkdir(root, "home"); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}

	if err := e.id.linkHelper(home); err != nil {
		t.Fatalf("linkHelper before the change: %v", err)
	}

	return replaceable{id: e.id, dir: dir, home: home}
}

// TestStepIdentityRefusesAReplaceableLauncher checks that the child refuses a
// launcher binary that the step user could replace.
//
// Removal test: remove the call of checkNotOpen from doLink.
func TestStepIdentityRefusesAReplaceableLauncher(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(dir string) error{
		"the step user owns the directory": func(dir string) error {
			// The mode gives no write permission: the owner can change the mode.
			return errors.Join(os.Chown(dir, stepUID, stepGID), syscall.Chmod(dir, 0o511))
		},
		"each user can write the directory": func(dir string) error {
			return syscall.Chmod(dir, 0o777)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := replaceableLauncher(t)

			if err := change(r.dir); err != nil {
				t.Fatalf("change: %v", err)
			}

			err := r.id.linkHelper(r.home)
			if err == nil || !strings.Contains(err.Error(), stepchild.ErrOpenProgram.Error()) {
				t.Fatalf("linkHelper = %v, want ErrOpenProgram", err)
			}
		})
	}
}

// TestStepIdentityBindHelper checks the bind through a real child: the node,
// the checked listener, and the failure of a second bind.
func TestStepIdentityBindHelper(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	_, sdir := stepDirOf(t, e)

	ln, err := e.id.bindHelper(sdir)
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

	if _, err = e.id.bindHelper(sdir); !errors.Is(err, ErrHelperSocket) {
		t.Fatalf("a second bind = %v, want ErrHelperSocket: EADDRINUSE", err)
	}
}

// TestStepIdentitySignalGroup checks that the child signals the group of a
// process of the step user, and that an empty group is success.
func TestStepIdentitySignalGroup(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)

	attr := sysProcAttr()
	attr.Credential = e.id.credential()

	cmd := exec.CommandContext(t.Context(), "sleep", "30")
	cmd.SysProcAttr = attr

	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}

	pgid := cmd.Process.Pid

	if err := e.id.signalGroup(pgid, syscall.SIGKILL); err != nil {
		t.Fatalf("signalGroup: %v", err)
	}

	if err := cmd.Wait(); err == nil {
		t.Fatal("the process ended with no error, want a kill")
	}

	// The group is empty now: ESRCH is success.
	if err := e.id.signalGroup(pgid, syscall.SIGKILL); err != nil {
		t.Fatalf("signalGroup of an empty group: %v", err)
	}
}

// TestStepIdentityStepDir checks the read of the working directory of a step
// through the child.
func TestStepIdentityStepDir(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)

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

	got, err := e.id.stepDir(checkout, "sub")
	if err != nil || got != filepath.Join(checkout, "sub") {
		t.Fatalf("stepDir = %q, %v, want the directory", got, err)
	}

	for _, dir := range []string{"../x", "/etc", "out", "missing"} {
		if _, err = e.id.stepDir(checkout, dir); !errors.Is(err, ErrStepChild) {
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

// errIDANoServer is the answer of the transport of a test that has no server.
var errIDANoServer = errors.New("the test has no server")

// idATransport counts the calls of the session exchange and answers none.
type idATransport struct {
	calls atomic.Int32
}

func (c *idATransport) Do(context.Context, *session.Request) (*session.Response, error) {
	c.calls.Add(1)

	return nil, errIDANoServer
}

// idAScript writes an executable shell script with the body into dir and
// returns its path. The step user can run it.
func idAScript(t *testing.T, dir, name, body string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o600); err != nil {
		t.Fatalf("write the script: %v", err)
	}

	if err := syscall.Chmod(path, 0o755); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	return path
}

// idAEntry is the owner and the mode of an entry.
type idAEntry struct {
	uid  uint32
	mode os.FileMode
}

// idASnapshot returns the owner and the mode of each path, with no following
// of a link.
func idASnapshot(t *testing.T, paths []string) []idAEntry {
	t.Helper()

	out := make([]idAEntry, 0, len(paths))

	for _, p := range paths {
		uid, mode := owner(t, p)
		out = append(out, idAEntry{uid: uid, mode: mode})
	}

	return out
}

// idAPrepare makes the entry at the name checkout and returns the paths whose
// owner and mode must not change.
type idAPrepare func(t *testing.T, base, checkout string) []string

// idAChild writes a fake child into base and returns its program.
type idAChild func(t *testing.T, base string) string

// TestMkdirRefusesAWrongOwner gives the step user a checkout that it did not
// make. A directory or a link at the name is refused by the child with
// EEXIST. A child that reports success for a directory of another owner is
// refused by the Lstat check of the launcher. Each row refuses with
// ErrStepOwner, changes no mode, ends the launcher with ExitSandbox and makes
// no session exchange.
//
// Removal test: remove the Lstat check of mkdir (checkDir), and the row of the
// other owner passes.
func TestMkdirRefusesAWrongOwner(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		prepare idAPrepare
		// child is nil for the real child.
		child idAChild
	}{
		{"a directory that exists with mode 0777", idAOpenDir, nil},
		{"a link at the name", idALinkAtName, nil},
		{"a child that made the directory with another owner", idAOtherOwnerDir, idALyingChild},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			idAMkdirRefused(t, tt.prepare, tt.child)
		})
	}
}

// idALyingChild writes a child that makes nothing and reports success.
func idALyingChild(t *testing.T, base string) string {
	t.Helper()

	return idAScript(t, base, "lying-child", "exit 0")
}

// idADir makes the directory path with the mode, set again after the umask.
func idADir(t *testing.T, path string, mode uint32) {
	t.Helper()

	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := syscall.Chmod(path, mode); err != nil {
		t.Fatalf("chmod: %v", err)
	}
}

// idAOpenDir makes a directory with mode 0777 at the name checkout.
func idAOpenDir(t *testing.T, _, checkout string) []string {
	t.Helper()

	idADir(t, checkout, 0o777)

	return []string{checkout}
}

// idALinkAtName makes a link at the name checkout to a directory with mode
// 0755 out of the work directory.
func idALinkAtName(t *testing.T, base, checkout string) []string {
	t.Helper()

	target := filepath.Join(base, "elsewhere")
	idADir(t, target, 0o755)

	if err := os.Symlink(target, checkout); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	return []string{checkout, target}
}

// idAOtherOwnerDir makes a directory with mode 0700 and the owner
// 65532:65532 at the name checkout.
func idAOtherOwnerDir(t *testing.T, _, checkout string) []string {
	t.Helper()

	idADir(t, checkout, 0o700)

	if err := os.Chown(checkout, 65532, 65532); err != nil {
		t.Fatalf("chown: %v", err)
	}

	return []string{checkout}
}

// idAMkdirRefused prepares the work directory of a step user with prepare and
// checks that the launcher refuses it: ErrStepOwner, launcher.ExitSandbox, no
// session exchange and no change of owner or mode. A non-nil child gives the
// program of a fake child.
func idAMkdirRefused(t *testing.T, prepare idAPrepare, child idAChild) {
	t.Helper()

	e := newChildEnv(t)

	work := filepath.Join(e.base, "work")
	idADir(t, work, 0o777)

	paths := prepare(t, e.base, filepath.Join(work, "checkout"))
	before := idASnapshot(t, paths)

	id := e.id
	if child != nil {
		id.exe = child(t, e.base)
	}

	transport := new(idATransport)
	r := idcRun(nil, id)
	r.cfg.WorkDir = work
	r.cfg.Handoff = runner.HandoffTokenPrefix + "0123456789abcdef"
	r.cfg.Client = &session.Client{
		Server: "https://server.invalid", Transport: transport, Release: "0.0.1", Now: nil, StepUser: nil,
	}
	NoSweep(r.cfg)

	if err := r.prepareDirs(); !errors.Is(err, ErrStepOwner) {
		t.Fatalf("prepareDirs = %v, want ErrStepOwner", err)
	}

	if code := r.runAfterSetup(t.Context()); code != launcher.ExitSandbox {
		t.Fatalf("runAfterSetup = %d, want ExitSandbox", code)
	}

	if n := transport.calls.Load(); n != 0 {
		t.Fatalf("the launcher made %d session calls, want none", n)
	}

	if after := idASnapshot(t, paths); !slices.Equal(before, after) {
		t.Fatalf("%v changed from %+v to %+v, want no change", paths, before, after)
	}
}

// TestStepDirInChildRefuses checks the step dir with a step user, where the
// child checks it, against the launcher user, where the launcher checks it.
// Each hostile dir is refused with the same reason as for the launcher user.
// The child alone refuses each hostile dir too, as if the launcher check
// failed. The launcher user starts no child.
//
// Removal test: remove the filepath.IsLocal check of phaseRun.stepDir, and the
// child still refuses ../x.
func TestStepDirInChildRefuses(t *testing.T) {
	t.Parallel()

	e := newChildEnv(t)
	checkout := idACheckout(t, e.base)

	withUser := idcRun(nil, e.id)
	withUser.checkout = checkout

	// The child of the launcher user leaves a mark when it starts.
	marked := idAScript(t, e.base, "marked-child", `: > "$0.ran"; exit 1`)
	alone := idcRun(nil, stepIdentity{user: nil, self: testOwner(t), exe: marked})
	alone.checkout = checkout

	for _, dir := range []string{"../x", e.base, "out", "file"} {
		_, err := withUser.stepDir(dir)
		_, aloneErr := alone.stepDir(dir)

		if !errors.Is(err, ErrStepRefused) || !errors.Is(aloneErr, ErrStepRefused) || err.Error() != aloneErr.Error() {
			t.Fatalf("stepDir(%q) = %v with a step user and %v alone, want the same refusal", dir, err, aloneErr)
		}

		if _, childErr := e.id.stepDir(checkout, dir); !errors.Is(childErr, ErrStepChild) {
			t.Fatalf("the child alone for %q = %v, want ErrStepChild", dir, childErr)
		}
	}

	idAStepDirPasses(t, withUser, alone, marked)
}

// idACheckout makes a checkout of the step user in base: the directory sub,
// the file file, and the link out to base.
func idACheckout(t *testing.T, base string) string {
	t.Helper()

	checkout := filepath.Join(base, "checkout")
	if err := os.MkdirAll(filepath.Join(checkout, "sub"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := os.WriteFile(filepath.Join(checkout, "file"), nil, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	for _, p := range []string{checkout, filepath.Join(checkout, "sub"), filepath.Join(checkout, "file")} {
		if err := os.Chown(p, stepUID, stepGID); err != nil {
			t.Fatalf("chown: %v", err)
		}
	}

	if err := os.Symlink(base, filepath.Join(checkout, "out")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	return checkout
}

// idAStepDirPasses checks that the directory sub passes with a step user and
// alone, and that the run alone started no child.
func idAStepDirPasses(t *testing.T, withUser, alone *phaseRun, marked string) {
	t.Helper()

	want := filepath.Join(withUser.checkout, "sub")
	got, err := withUser.stepDir("sub")
	gotAlone, aloneErr := alone.stepDir("sub")

	if err != nil || aloneErr != nil || got != want || gotAlone != want {
		t.Fatalf("stepDir(sub) = %q, %v with a step user and %q, %v alone, want %q", got, err, gotAlone, aloneErr, want)
	}

	if _, err = os.Lstat(marked + ".ran"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the mark of the child = %v, want none: the launcher user starts no child", err)
	}
}
