package stepchild_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// receiveFile reads the one message of an open or create operation and returns
// the file in it.
func receiveFile(t *testing.T, peer *os.File) *os.File {
	t.Helper()

	buf := make([]byte, 8)
	oob := make([]byte, syscall.CmsgSpace(8))

	n, oobn, _, _, err := syscall.Recvmsg(int(peer.Fd()), buf, oob, syscall.MSG_CMSG_CLOEXEC|syscall.MSG_DONTWAIT)
	if err != nil || n != 1 || buf[0] != stepchild.FilePayload {
		t.Fatalf("recvmsg = %d bytes %q, %v, want the byte F", n, buf[:max(n, 0)], err)
	}

	msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
	if err != nil || len(msgs) != 1 {
		t.Fatalf("control messages = %v, %v, want one", msgs, err)
	}

	fds, err := syscall.ParseUnixRights(&msgs[0])
	if err != nil || len(fds) != 1 {
		t.Fatalf("descriptors = %v, %v, want one", fds, err)
	}

	f := os.NewFile(uintptr(fds[0]), "received")
	t.Cleanup(func() { closeFile(t, f) })

	return f
}

// TestStepChildCreateAndOpen checks that create sends a new file with mode 0600
// that the launcher can write, and that open sends the same file to read.
func TestStepChildCreateAndOpen(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	ch := channel(t)

	if code, errOut := bindChild(new(fake), ch.child, "create", dir, "tfplan"); code != 0 {
		t.Fatalf("create exit %d: %s", code, errOut)
	}

	if _, err := receiveFile(t, ch.peer).WriteString("plan"); err != nil {
		t.Fatalf("write the received file: %v", err)
	}

	info, err := os.Lstat(filepath.Join(dir, "tfplan"))
	if err != nil || info.Mode() != 0o600 {
		t.Fatalf("file = %v, %v, want a regular file with mode 0600", info, err)
	}

	if code, errOut := bindChild(new(fake), ch.child, "open", dir, "tfplan"); code != 0 {
		t.Fatalf("open exit %d: %s", code, errOut)
	}

	buf := make([]byte, 8)
	if n, rerr := receiveFile(t, ch.peer).Read(buf); rerr != nil || string(buf[:n]) != "plan" {
		t.Fatalf("read = %q, %v, want plan", buf[:n], rerr)
	}

	noMessage(t, ch.peer)
}

// hostileTree makes a checkout with links, a pipe and a directory, and a
// directory beside it. It returns their parent.
func hostileTree(t *testing.T) string {
	t.Helper()

	base := t.TempDir()
	dir, outside := filepath.Join(base, "checkout"), filepath.Join(base, "outside")

	for _, d := range []string{filepath.Join(dir, "sub"), outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}

	for _, p := range []string{filepath.Join(outside, "secret"), filepath.Join(dir, "exists")} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	links := map[string]string{"dirlink": outside, "filelink": filepath.Join(outside, "secret"), "dangling": "none"}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatalf("symlink: %v", err)
		}
	}

	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	return base
}

// TestStepChildFileRefuses is the table of the hostile inputs of open and
// create. Each row ends with exit code 1, sends no descriptor and changes
// nothing.
func TestStepChildFileRefuses(t *testing.T) {
	t.Parallel()

	base := hostileTree(t)
	dir, outside := filepath.Join(base, "checkout"), filepath.Join(base, "outside")

	cases := []struct {
		name string
		args []string
		want string
	}{
		{"open with no path", []string{"open", dir}, stepchild.ErrArgs.Error()},
		{"open with one more argument", []string{"open", dir, "exists", "x"}, stepchild.ErrArgs.Error()},
		{"open in a relative checkout", []string{"open", "checkout", "exists"}, stepchild.ErrArgs.Error()},
		{"open out of the checkout", []string{"open", dir, "../outside/secret"}, stepchild.ErrArgs.Error()},
		{"open an absolute path", []string{"open", dir, outside + "/secret"}, stepchild.ErrArgs.Error()},
		{"open a path that is not clean", []string{"open", dir, "sub/../exists"}, stepchild.ErrArgs.Error()},
		{"open the checkout", []string{"open", dir, "."}, stepchild.ErrArgs.Error()},
		{"open a path with NUL", []string{"open", dir, "a\x00b"}, stepchild.ErrArgs.Error()},
		{"open a missing file", []string{"open", dir, "none"}, stepchild.ErrNoFile.Error()},
		{"open a directory", []string{"open", dir, "sub"}, stepchild.ErrFileNode.Error()},
		{"open a pipe", []string{"open", dir, "pipe"}, stepchild.ErrFileNode.Error()},
		{"open through a directory link", []string{"open", dir, "dirlink/secret"}, "open the file"},
		{"open a link out of the checkout", []string{"open", dir, "filelink"}, "open the file"},
		{"create an entry that exists", []string{"create", dir, "exists"}, "open the file"},
		{"create at a link", []string{"create", dir, "dangling"}, "open the file"},
		{"create through a directory link", []string{"create", dir, "dirlink/new"}, "open the file"},
		{"create out of the checkout", []string{"create", dir, "../new"}, stepchild.ErrArgs.Error()},
	}

	before := entries(t, base)

	t.Run("rows", func(t *testing.T) {
		t.Parallel()

		for _, tc := range cases {
			ch := channel(t)

			code, errOut := bindChild(new(fake), ch.child, tc.args...)
			if code != 1 || !strings.Contains(errOut, tc.want) || strings.Count(errOut, "\n") != 1 {
				t.Errorf("%s: exit %d, %q, want 1 and one line with %q", tc.name, code, errOut, tc.want)
			}

			noMessage(t, ch.peer)
		}

		if after := entries(t, base); after != before {
			t.Fatalf("tree = %s, want no change of %s", after, before)
		}
	})
}

// TestStepChildFileRefusesALinkedCheckout checks that the child opens and makes
// no file when a step moved the checkout and left a link in its place.
//
// Removal test: open the checkout with openRoot.
func TestStepChildFileRefusesALinkedCheckout(t *testing.T) {
	t.Parallel()

	base := hostileTree(t)

	link := filepath.Join(base, "linked")
	if err := os.Symlink(filepath.Join(base, "outside"), link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	before := entries(t, base)

	for _, args := range [][]string{{"open", link, "secret"}, {"create", link, "new"}} {
		ch := channel(t)

		if code, errOut := bindChild(new(fake), ch.child, args...); code != 1 ||
			!strings.Contains(errOut, "open the directory") {
			t.Errorf("%s: exit %d, %q, want the link refused", args[0], code, errOut)
		}

		noMessage(t, ch.peer)
	}

	if after := entries(t, base); after != before {
		t.Fatalf("tree = %s, want no change of %s", after, before)
	}
}

// TestStepChildFileChecksTheOwner checks that the child sends no file from a
// checkout of another user, also when it could open it.
func TestStepChildFileChecksTheOwner(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	sys := new(fake).system()
	sys.Euid = func() int { return os.Geteuid() + 1 }

	ch := channel(t)
	if code, errOut := bindChildAs(sys, ch.child, "open", dir, "f"); code != 1 ||
		!strings.Contains(errOut, stepchild.ErrOwner.Error()) {
		t.Fatalf("exit %d, %q, want the owner refused", code, errOut)
	}

	noMessage(t, ch.peer)
}

// TestStepChildFileNeedsAChannel checks that the child opens nothing when its
// standard output is not a channel.
func TestStepChildFileNeedsAChannel(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if res := call(new(fake), nil, "", "create", dir, "tfplan"); res.code != 1 ||
		!strings.Contains(res.stderr, stepchild.ErrNoChannel.Error()) {
		t.Fatalf("result = %+v, want the channel refused", res)
	}

	if _, err := os.Lstat(filepath.Join(dir, "tfplan")); err == nil {
		t.Fatal("the child made a file with no channel")
	}
}
