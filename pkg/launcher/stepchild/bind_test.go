//go:build linux

package stepchild_test

import (
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// shortTree makes the step directory s-0 in base/id. A test gives the
// directory of its top-level test as base, so that the path of the socket fits
// sun_path.
func shortTree(t *testing.T, base, id string) string {
	t.Helper()

	sdir := filepath.Join(base, id, "s-0")
	if err := os.MkdirAll(sdir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	return sdir
}

// ends are the two ends of a SOCK_SEQPACKET socketpair: the child end, which
// is the standard output of the child, and the end of the launcher.
type ends struct {
	child, peer *os.File
}

// channel returns the two ends of a SOCK_SEQPACKET socketpair: the end of the
// child as a file, and the end of the launcher.
func channel(t *testing.T) ends {
	t.Helper()

	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("socketpair: %v", err)
	}

	child := os.NewFile(uintptr(fds[0]), "child")
	t.Cleanup(func() { closeFile(t, child) })

	peer := os.NewFile(uintptr(fds[1]), "peer")
	t.Cleanup(func() { closeFile(t, peer) })

	return ends{child: child, peer: peer}
}

// closeFile closes f and logs a failure.
func closeFile(t *testing.T, f *os.File) {
	t.Helper()

	if err := f.Close(); err != nil {
		t.Logf("close %s: %v", f.Name(), err)
	}
}

// bindChild runs the bind operation with ch as standard output.
func bindChild(f *fake, ch *os.File, args ...string) (int, string) {
	return bindChildAs(f.system(), ch, args...)
}

// bindChildAs runs the bind operation with the calls of sys.
func bindChildAs(sys stepchild.System, ch io.Writer, args ...string) (int, string) {
	var errOut strings.Builder

	code := stepchild.Main(args, &errOut, &stepchild.IO{
		Stdin: strings.NewReader(""), Stdout: ch, Environ: nil, Sys: sys, Files: nil,
	})

	return code, errOut.String()
}

// receive reads the one message of the child: it checks the data (the byte L,
// the device and the inode of the node) and returns the descriptors in it.
func receive(t *testing.T, peer *os.File, node string) []int {
	t.Helper()

	buf := make([]byte, 2*stepchild.PayloadLen)
	oob := make([]byte, syscall.CmsgSpace(8))

	n, oobn, flags, _, err := syscall.Recvmsg(int(peer.Fd()), buf, oob, syscall.MSG_CMSG_CLOEXEC)
	if err != nil || n != stepchild.PayloadLen || buf[0] != stepchild.SocketPayload || flags&syscall.MSG_CTRUNC != 0 {
		t.Fatalf(
			"recvmsg = %d bytes, flags %d, %v, want %d bytes that start with L",
			n,
			flags,
			err,
			stepchild.PayloadLen,
		)
	}

	info, err := os.Lstat(node)
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no stat of the node")
	}

	dev, ino := binary.LittleEndian.Uint64(buf[1:9]), binary.LittleEndian.Uint64(buf[9:stepchild.PayloadLen])
	if st.Dev != dev || st.Ino != ino {
		t.Fatalf("report = device %d inode %d, want device %d inode %d", dev, ino, st.Dev, st.Ino)
	}

	msgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
	if err != nil || len(msgs) != 1 {
		t.Fatalf("control messages = %v, %v, want one", msgs, err)
	}

	fds, err := syscall.ParseUnixRights(&msgs[0])
	if err != nil {
		t.Fatalf("parse the descriptors: %v", err)
	}

	return fds
}

// TestStepChildBind checks the bind: the node is a socket with mode 0600, and
// the listener comes to the launcher in one message with the byte L, the device
// and the inode of the node, and one descriptor.
func TestStepChildBind(t *testing.T) {
	t.Parallel()

	sdir := shortTree(t, t.TempDir(), "a")
	ch := channel(t)

	if code, errOut := bindChild(new(fake), ch.child, "bind", sdir, stepchild.HelperSocket); code != 0 {
		t.Fatalf("bind exit %d: %s", code, errOut)
	}

	info, err := os.Lstat(filepath.Join(sdir, stepchild.HelperSocket))
	if err != nil || info.Mode().Type() != os.ModeSocket || info.Mode().Perm() != 0o600 {
		t.Fatalf("node = %v, %v, want a socket with mode 0600", info, err)
	}

	fds := receive(t, ch.peer, filepath.Join(sdir, stepchild.HelperSocket))
	if len(fds) != 1 {
		t.Fatalf("descriptors = %v, want one", fds)
	}

	listener := os.NewFile(uintptr(fds[0]), "listener")
	t.Cleanup(func() { closeFile(t, listener) })

	if v, gerr := syscall.GetsockoptInt(fds[0], syscall.SOL_SOCKET, syscall.SO_ACCEPTCONN); gerr != nil || v != 1 {
		t.Fatalf("SO_ACCEPTCONN = %d, %v, want 1: the socket listens", v, gerr)
	}

	noMessage(t, ch.peer)
}

// noMessage checks that nothing came to the launcher on the channel.
func noMessage(t *testing.T, peer *os.File) {
	t.Helper()

	buf := make([]byte, 8)
	oob := make([]byte, syscall.CmsgSpace(8))

	if n, _, _, _, err := syscall.Recvmsg(int(peer.Fd()), buf, oob, syscall.MSG_DONTWAIT); err == nil {
		t.Fatalf("the child sent %d bytes, want no message", n)
	}
}

// TestStepChildBindRefuses is the table of the hostile inputs of bind. Each row
// ends with exit code 1 and no message to the launcher.
//
// Removal test: remove the allowlist of the name, and the row "another name"
// binds a socket.
func TestStepChildBindRefuses(t *testing.T) {
	t.Parallel()

	long := "/" + strings.Repeat("a", stepchild.MaxSocketPath-len("/s-0/"+stepchild.HelperSocket)) + "/s-0"

	tests := []struct {
		name string
		args func(sdir string) []string
	}{
		{"another name", func(s string) []string { return []string{"bind", s, "other.sock"} }},
		{"parent steps in the name", func(s string) []string { return []string{"bind", s, "../helper.sock"} }},
		{"a slash in the name", func(s string) []string { return []string{"bind", s, "a/helper.sock"} }},
		{"a directory that is not a step directory", func(s string) []string {
			return []string{"bind", filepath.Dir(s), stepchild.HelperSocket}
		}},
		{"a relative directory", func(string) []string { return []string{"bind", "s-0", stepchild.HelperSocket} }},
		{"a path of 108 bytes", func(string) []string { return []string{"bind", long, stepchild.HelperSocket} }},
		{"a second operation", func(s string) []string {
			return []string{"bind", s, stepchild.HelperSocket, "bind", s, stepchild.HelperSocket}
		}},
		{"no name", func(s string) []string { return []string{"bind", s} }},
	}

	base := t.TempDir()

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sdir := shortTree(t, base, strconv.Itoa(i))
			ch := channel(t)

			if code, _ := bindChild(new(fake), ch.child, tt.args(sdir)...); code != 1 {
				t.Fatalf("exit %d, want 1", code)
			}

			noMessage(t, ch.peer)

			if names, err := os.ReadDir(sdir); err != nil || len(names) != 0 {
				t.Fatalf("directory = %v, %v, want it empty", names, err)
			}
		})
	}
}

// node is a step directory with an entry at the socket name.
type node struct {
	sdir string
	// path is the entry at the socket name.
	path string
	// target is the file that must stay unchanged.
	target string
}

// existingNode makes a step directory with an entry at the socket name: a
// file, or a link to another file.
func existingNode(t *testing.T, base, kind string) node {
	t.Helper()

	sdir := shortTree(t, base, kind)
	path := filepath.Join(sdir, stepchild.HelperSocket)
	target := filepath.Join(filepath.Dir(sdir), "target")

	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if kind == "file" {
		return node{sdir: sdir, path: target, target: target}
	}

	if err := os.Symlink(target, path); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	return node{sdir: sdir, path: path, target: target}
}

// TestStepChildBindNodeExists checks that a node at the name gives a failed
// bind, and that the child neither unlinks it nor tries again. A link at the
// name is such a node: the target stays untouched.
func TestStepChildBindNodeExists(t *testing.T) {
	t.Parallel()

	base := t.TempDir()

	for _, kind := range []string{"link", "file"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			n := existingNode(t, base, kind)
			if kind == "file" {
				// A regular file at the socket name.
				n.path = filepath.Join(n.sdir, stepchild.HelperSocket)
				if err := os.WriteFile(n.path, []byte("keep"), 0o600); err != nil {
					t.Fatalf("write: %v", err)
				}

				n.target = n.path
			}

			ch := channel(t)
			if code, _ := bindChild(new(fake), ch.child, "bind", n.sdir, stepchild.HelperSocket); code != 1 {
				t.Fatalf("exit %d, want 1", code)
			}

			noMessage(t, ch.peer)
			assertKept(t, n)
		})
	}
}

// assertKept checks that the entry and its target are as before the bind.
func assertKept(t *testing.T, n node) {
	t.Helper()

	if _, err := os.Lstat(n.path); err != nil {
		t.Fatalf("the node = %v, want it kept", err)
	}

	if got, err := os.ReadFile(filepath.Clean(n.target)); err != nil || string(got) != "keep" {
		t.Fatalf("target = %q, %v, want it unchanged", got, err)
	}
}

// TestStepChildBindChecksTheNode checks that a node with another owner fails
// closed after the bind, and that the child sends nothing.
//
// Removal test: remove the owner check of the node, and this test sends the
// listener.
func TestStepChildBindChecksTheNode(t *testing.T) {
	t.Parallel()

	sdir := shortTree(t, t.TempDir(), "a")
	ch := channel(t)

	sys := new(fake).system()
	sys.Euid = func() int { return os.Geteuid() + 1 }

	if code, _ := bindChildAs(sys, ch.child, "bind", sdir, stepchild.HelperSocket); code != 1 {
		t.Fatalf("exit %d, want 1: the owner of the node is not the user of the child", code)
	}

	noMessage(t, ch.peer)
}

// TestStepChildBindRefusesLinkedDirectory checks that a link at the step
// directory fails the bind: the child makes no node at the target of the link,
// and sends nothing.
//
// Removal test: open the directory with no O_NOFOLLOW,
// and the child makes helper.sock at the target.
func TestStepChildBindRefusesLinkedDirectory(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	outside := shortTree(t, base, "outside")
	sdir := filepath.Join(base, "link", "s-0")

	if err := os.Mkdir(filepath.Dir(sdir), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := os.Symlink(outside, sdir); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	ch := channel(t)
	if code, _ := bindChild(new(fake), ch.child, "bind", sdir, stepchild.HelperSocket); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}

	noMessage(t, ch.peer)

	if _, err := os.Lstat(filepath.Join(outside, stepchild.HelperSocket)); err == nil {
		t.Fatal("helper.sock exists outside the step directory, want none")
	}
}

// TestStepChildBindNeedsAChannel checks that a standard output that is not a
// descriptor of the launcher fails the bind before it makes a node.
func TestStepChildBindNeedsAChannel(t *testing.T) {
	t.Parallel()

	sdir := shortTree(t, t.TempDir(), "a")

	code, _ := bindChildAs(new(fake).system(), new(strings.Builder), "bind", sdir, stepchild.HelperSocket)
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}

	if names, err := os.ReadDir(sdir); err != nil || len(names) != 0 {
		t.Fatalf("directory = %v, %v, want it empty", names, err)
	}
}
