//go:build linux

package run

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// helperModeVar marks the child process of TestHelperSocketModeAndOwner.
const helperModeVar = "LAUNCHER_TEST_SOCKET_MODE"

// inProcessIdentity returns the identity of the launcher user, which binds the
// socket in process. The bind checks the user only, so the group is not set.
func inProcessIdentity(t *testing.T) stepIdentity {
	t.Helper()

	return stepIdentity{
		user: nil,
		self: launcher.Owner{UID: testUID(t), GID: 0},
		exe:  childExe,
	}
}

// makeStepDir makes a directory of a step with mode 0700 and returns its path.
func makeStepDir(t *testing.T, root, name string) string {
	t.Helper()

	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("make %s: %v", dir, err)
	}

	return dir
}

// checkNoEntry fails the test when path exists.
func checkNoEntry(t *testing.T, path string) {
	t.Helper()

	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lstat %s = %v, want no entry", path, err)
	}
}

func TestHelperSocketPathContained(t *testing.T) {
	t.Parallel()

	const victim = "victim.sock"

	rows := []struct {
		name  string
		setup func(t *testing.T, sDir, outside string)
	}{
		{
			name: "a link at helper.sock",
			setup: func(t *testing.T, sDir, outside string) {
				t.Helper()

				makeStepDir(t, filepath.Dir(sDir), filepath.Base(sDir))

				link := filepath.Join(sDir, stepchild.HelperSocket)
				if err := os.Symlink(filepath.Join(outside, victim), link); err != nil {
					t.Fatalf("symlink: %v", err)
				}
			},
		},
		{
			name: "a directory at helper.sock",
			setup: func(t *testing.T, sDir, _ string) {
				t.Helper()

				makeStepDir(t, filepath.Dir(sDir), filepath.Base(sDir))

				if err := os.Mkdir(filepath.Join(sDir, stepchild.HelperSocket), 0o700); err != nil {
					t.Fatalf("mkdir: %v", err)
				}
			},
		},
		{
			name: "a link at the per-step directory to a directory outside the step root",
			setup: func(t *testing.T, sDir, outside string) {
				t.Helper()

				if err := os.Symlink(outside, sDir); err != nil {
					t.Fatalf("symlink: %v", err)
				}
			},
		},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			checkContainedBind(t, row.setup)
		})
	}
}

// childStepDir makes the step directory s-0 through the step child.
func childStepDir(t *testing.T, e childEnv) {
	t.Helper()

	root, err := os.OpenRoot(e.stepRoot)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}

	t.Cleanup(func() { closeRoot(root) })

	if err = e.id.mkdir(root, "s-0"); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
}

// checkContainedBind makes the step directory with setup, runs the bind of the
// socket, and checks that the bind fails with no listener and that it wrote no
// node outside the step root.
func checkContainedBind(t *testing.T, setup func(t *testing.T, sDir, outside string)) {
	t.Helper()

	base := pathDir(t)
	steps := filepath.Join(base, "steps")
	outside := filepath.Join(base, "outside")

	for _, dir := range []string{steps, outside} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	sDir := filepath.Join(steps, "s-0")
	setup(t, sDir, outside)

	l, err := inProcessIdentity(t).bindHelper(sDir)
	if l != nil {
		closeListener(t, l)
	}

	if !errors.Is(err, ErrHelperSocket) || l != nil {
		t.Fatalf("bindHelper = %v, %v; want ErrHelperSocket and no listener", l, err)
	}

	checkNoEntry(t, filepath.Join(outside, "victim.sock"))
	checkNoEntry(t, filepath.Join(outside, stepchild.HelperSocket))
}

func TestHelperSocketBindsOnce(t *testing.T) {
	t.Parallel()

	steps := filepath.Join(pathDir(t), "steps")
	if err := os.Mkdir(steps, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	sDir := makeStepDir(t, steps, "s-0")
	path := filepath.Join(sDir, stepchild.HelperSocket)

	// An old socket node: a listener that closes without unlink leaves it.
	old, err := listenUnix(path)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	old.SetUnlinkOnClose(false)
	closeListener(t, old)

	before, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat the old node: %v", err)
	}

	calls := 0
	listen := func(p string) (*net.UnixListener, error) {
		calls++

		return listenUnix(p)
	}

	l, err := inProcessIdentity(t).bindHelperWith(sDir, listen)
	if l != nil {
		closeListener(t, l)
	}

	if !errors.Is(err, ErrHelperSocket) || l != nil {
		t.Fatalf("bindHelperWith = %v, %v; want ErrHelperSocket and no listener", l, err)
	}

	if calls != 1 {
		t.Fatalf("bind calls = %d, want 1", calls)
	}

	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("the old node was removed or replaced: %v", err)
	}
}

// TestHelperSocketModeAndOwner runs TestHelperSocketModeChild in a child
// process. The child sets the umask of its process to 0, and the umask is
// shared by every test of the test process.
func TestHelperSocketModeAndOwner(t *testing.T) {
	t.Parallel()

	cmd := exec.CommandContext(t.Context(), "/proc/self/exe",
		"-test.run=^TestHelperSocketModeChild$", "-test.count=1")
	cmd.Env = []string{helperModeVar + "=1"}

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the child failed: %v\n%s", err, out)
	}
}

// TestHelperSocketModeChild is the child of TestHelperSocketModeAndOwner. It
// runs only with helperModeVar set.
func TestHelperSocketModeChild(t *testing.T) {
	t.Parallel()

	if os.Getenv(helperModeVar) != "1" {
		t.Skip("runs only as the child of TestHelperSocketModeAndOwner")
	}

	syscall.Umask(0)

	t.Run("the launcher binds in process", func(t *testing.T) {
		t.Parallel()

		steps := filepath.Join(pathDir(t), "steps")
		if err := os.Mkdir(steps, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		sDir := makeStepDir(t, steps, "s-0")

		l, err := inProcessIdentity(t).bindHelper(sDir)
		if err != nil {
			t.Fatalf("bindHelper: %v", err)
		}

		closeListener(t, l)
		checkSocketNode(t, filepath.Join(sDir, stepchild.HelperSocket), testUID(t))
	})

	t.Run("the step child binds as the step user", func(t *testing.T) {
		t.Parallel()

		e := newChildEnv(t)
		childStepDir(t, e)

		sDir := filepath.Join(e.stepRoot, "s-0")

		l, err := e.id.bindHelper(sDir)
		if err != nil {
			t.Fatalf("bindHelper: %v", err)
		}

		closeListener(t, l)
		checkSocketNode(t, filepath.Join(sDir, stepchild.HelperSocket), stepUID)
	})
}

// checkSocketNode checks with Lstat that path is a socket node with mode 0600
// and the owner uid.
func checkSocketNode(t *testing.T, path string, uid uint32) {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat the node: %v", err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("the node has no Stat_t")
	}

	if info.Mode().Type() != os.ModeSocket || info.Mode().Perm() != launcher.ModeSocket {
		t.Fatalf("node mode = %v, want a socket with mode %o", info.Mode(), launcher.ModeSocket)
	}

	if st.Uid != uid {
		t.Fatalf("node owner = %d, want %d", st.Uid, uid)
	}
}

func TestHelperListenerChecked(t *testing.T) {
	t.Parallel()

	t.Run("a TCP listener is refused: SO_DOMAIN is not AF_UNIX", func(t *testing.T) {
		t.Parallel()

		var lc net.ListenConfig

		tcp, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen tcp: %v", err)
		}

		t.Cleanup(func() { closeTCP(t, tcp) })

		tl, ok := tcp.(*net.TCPListener)
		if !ok {
			t.Fatal("the listener is not a TCP listener")
		}

		f, err := tl.File()
		if err != nil {
			t.Fatalf("file: %v", err)
		}

		t.Cleanup(func() { closeFile(t, f) })

		checkRefusedListener(t, int(f.Fd()))
	})

	t.Run("a SOCK_SEQPACKET listener is refused: SO_TYPE is not SOCK_STREAM", func(t *testing.T) {
		t.Parallel()

		want := filepath.Join(pathDir(t), "h.sock")
		fd := socketFD(t, syscall.AF_UNIX, syscall.SOCK_SEQPACKET)

		if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: want}); err != nil {
			t.Fatalf("bind: %v", err)
		}

		if err := syscall.Listen(fd, 1); err != nil {
			t.Fatalf("listen: %v", err)
		}

		checkRefusedListener(t, fd)
	})
}

// checkRefusedListener fails the test unless checkSocket refuses fd with
// ErrHelperSocket and the exit code of the sandbox.
func checkRefusedListener(t *testing.T, fd int) {
	t.Helper()

	err := checkSocket(fd, "/unused/path")
	if !errors.Is(err, ErrHelperSocket) {
		t.Fatalf("checkSocket = %v, want ErrHelperSocket", err)
	}

	if code := exitFor(err); code != launcher.ExitSandbox {
		t.Fatalf("exit code = %d, want ExitSandbox", code)
	}
}

// closeTCP closes l and logs a failure other than a close that happened.
func closeTCP(t *testing.T, l net.Listener) {
	t.Helper()

	if err := l.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Logf("close the tcp listener: %v", err)
	}
}
