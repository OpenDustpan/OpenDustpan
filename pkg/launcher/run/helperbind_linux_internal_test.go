//go:build linux

package run

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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

	t.Run("the bind of the step child", func(t *testing.T) {
		t.Parallel()

		runTestChild(t, exec.CommandContext(t.Context(), "/proc/self/exe",
			"-test.run=^TestHelperSocketChildContained$", "-test.count=1"))
	})
}

// runTestChild runs cmd, a test of this binary, in a child process with only
// helperModeVar in its environment. With no TMPDIR, the temporary directories
// of the child are in /tmp, where the step user can reach them. The umask of
// the child is its own.
func runTestChild(t *testing.T, cmd *exec.Cmd) {
	t.Helper()

	cmd.Env = []string{helperModeVar + "=1"}

	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the child failed: %v\n%s", err, out)
	}
}

// TestHelperSocketChildContained runs the bind operation of the step child, as
// the step user, on each hostile step directory. The directory outside the
// step root is writable by the step user, so that only the containment of the
// bind stops it. It runs only as the child of TestHelperSocketPathContained.
func TestHelperSocketChildContained(t *testing.T) {
	t.Parallel()

	if os.Getenv(helperModeVar) != "1" {
		t.Skip("runs only as the child of TestHelperSocketPathContained")
	}

	rows := []struct {
		name  string
		setup func(t *testing.T, e childEnv, sDir, outside string)
	}{
		{"a link at helper.sock", childLinkAtSocket},
		{"a directory at helper.sock", childDirAtSocket},
		{"a link at the per-step directory to a directory outside the step root", childLinkAtStepDir},
	}

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()

			checkChildContainedBind(t, row.setup)
		})
	}
}

// checkChildContainedBind makes a child environment and a directory outside
// the step root that the step user can write, runs setup, and checks that the
// bind of the step child fails with no listener and no node outside.
func checkChildContainedBind(t *testing.T, setup func(t *testing.T, e childEnv, sDir, outside string)) {
	t.Helper()

	e := newChildEnv(t)
	outside := filepath.Join(e.base, "outside")

	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	// The step user may write here: only the containment of the bind keeps
	// the node out.
	if err := syscall.Chmod(outside, 0o777); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	sDir := filepath.Join(e.stepRoot, "s-0")
	setup(t, e, sDir, outside)

	l, err := e.id.bindHelper(sDir)
	if l != nil {
		closeListener(t, l)
	}

	if !errors.Is(err, ErrHelperSocket) || l != nil {
		t.Fatalf("bindHelper = %v, %v; want ErrHelperSocket and no listener", l, err)
	}

	checkNoEntry(t, filepath.Join(outside, "victim.sock"))
	checkNoEntry(t, filepath.Join(outside, stepchild.HelperSocket))
}

// childLinkAtSocket puts a link into outside at helper.sock of a step
// directory that the step child made.
func childLinkAtSocket(t *testing.T, e childEnv, sDir, outside string) {
	t.Helper()

	childStepDir(t, e)

	link := filepath.Join(sDir, stepchild.HelperSocket)
	if err := os.Symlink(filepath.Join(outside, "victim.sock"), link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
}

// childDirAtSocket puts a directory at helper.sock of a step directory that
// the step child made.
func childDirAtSocket(t *testing.T, e childEnv, sDir, _ string) {
	t.Helper()

	childStepDir(t, e)

	if err := os.Mkdir(filepath.Join(sDir, stepchild.HelperSocket), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
}

// childLinkAtStepDir puts a link to outside at the step directory.
func childLinkAtStepDir(t *testing.T, _ childEnv, sDir, outside string) {
	t.Helper()

	if err := os.Symlink(outside, sDir); err != nil {
		t.Fatalf("symlink: %v", err)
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

	runTestChild(t, exec.CommandContext(t.Context(), "/proc/self/exe",
		"-test.run=^TestHelperSocketModeChild$", "-test.count=1"))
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

		// The report names a good node, so only the type of the listener is wrong.
		dir := pathDir(t)
		b := bindThrough(t, dir)

		checkRefusedListener(t, dir, msg(b.payload, syscall.UnixRights(int(f.Fd()))), "AF_UNIX")
	})

	t.Run("a SOCK_SEQPACKET listener is refused: SO_TYPE is not SOCK_STREAM", func(t *testing.T) {
		t.Parallel()

		dir := pathDir(t)
		fd, payload := seqpacketThrough(t, dir)

		checkRefusedListener(t, dir, msg(payload, syscall.UnixRights(fd)), "SOCK_STREAM")
	})
}

// seqpacketThrough binds a listening SOCK_SEQPACKET socket at helper.sock in
// dir, through an O_PATH descriptor of dir as the child binds, with mode 0600.
// It returns the descriptor and the good report of its node.
func seqpacketThrough(t *testing.T, dir string) (int, []byte) {
	t.Helper()

	dfd, err := syscall.Open(dir, oPath|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}

	own(t, dfd)

	fd := socketFD(t, syscall.AF_UNIX, syscall.SOCK_SEQPACKET)
	name := "/proc/self/fd/" + strconv.Itoa(dfd) + "/" + stepchild.HelperSocket

	if err = syscall.Bind(fd, &syscall.SockaddrUnix{Name: name}); err != nil {
		t.Fatalf("bind: %v", err)
	}

	if err = syscall.Listen(fd, 1); err != nil {
		t.Fatalf("listen: %v", err)
	}

	node := filepath.Join(dir, stepchild.HelperSocket)
	if err = syscall.Chmod(node, 0o600); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	return fd, payloadOf(t, node)
}

// checkRefusedListener sends m as the one message of a fake child, and fails
// the test unless receiveListener refuses it with ErrHelperSocket, the reason
// text check and the exit code of the sandbox, and returns no listener.
func checkRefusedListener(t *testing.T, dir string, m send, check string) {
	t.Helper()

	l, err := receiveListener(deliver(t, []send{m}), dir, euid(t))
	if l != nil {
		closeListener(t, l)
		t.Fatal("receiveListener returned a listener, want none")
	}

	if !errors.Is(err, ErrHelperSocket) || !strings.Contains(err.Error(), check) {
		t.Fatalf("receiveListener = %v, want ErrHelperSocket from the %s check", err, check)
	}

	if code := exitFor(err); code != launcher.ExitSandbox {
		t.Fatalf("exit code = %d, want ExitSandbox", code)
	}
}

// TestStartStepHelper binds the socket of a step and serves it: the token for
// the server host. A refused configuration leaves no listener that answers.
func TestStartStepHelper(t *testing.T) {
	t.Parallel()

	t.Run("the helper answers on the socket of the step", func(t *testing.T) {
		t.Parallel()

		sDir := makeStepDir(t, pathDir(t), "s-0")

		s, err := inProcessIdentity(t).startStepHelper(sDir, testURL(t), testToken, noGit())
		if err != nil {
			t.Fatalf("startStepHelper: %v", err)
		}

		c := dialHelper(t, filepath.Join(sDir, stepchild.HelperSocket))
		sendAll(c, []byte(tofuLine))

		if got := readReply(t, c); string(got) != tokenAnswer {
			t.Fatalf("the answer = %q, want %q", got, tokenAnswer)
		}

		checkDenials(t, denialsAfterClose(t, s), nil)
	})

	t.Run("an empty token starts no helper", func(t *testing.T) {
		t.Parallel()

		sDir := makeStepDir(t, pathDir(t), "s-0")

		s, err := inProcessIdentity(t).startStepHelper(sDir, testURL(t), "", noGit())
		if err == nil || s != nil {
			t.Fatalf("startStepHelper = %v, %v, want an error and no helper", s, err)
		}

		path := filepath.Join(sDir, stepchild.HelperSocket)
		if c, derr := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"}); derr == nil {
			closeTestConn(t, c)
			t.Fatal("dial after the refusal succeeded, want an error")
		}
	})
}

// closeTCP closes l and logs a failure other than a close that happened.
func closeTCP(t *testing.T, l net.Listener) {
	t.Helper()

	if err := l.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Logf("close the tcp listener: %v", err)
	}
}
