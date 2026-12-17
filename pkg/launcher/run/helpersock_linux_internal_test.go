//go:build linux

package run

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// recorder records the descriptors that the launcher receives and closes.
type recorder struct {
	received []int
	closed   []int
	parseErr error
}

// calls returns the system calls with the recording around them.
func (r *recorder) calls() sockCalls {
	sys := realSock()

	return sockCalls{
		recvmsg: func(fd int, p, oob []byte, flags int) (int, int, int, error) {
			n, oobn, recvflags, err := sys.recvmsg(fd, p, oob, flags)
			if err == nil {
				m, perr := parseMessage(oob[:oobn])
				r.received = append(r.received, m.fds...)
				r.parseErr = errors.Join(r.parseErr, perr)
			}

			return n, oobn, recvflags, err
		},
		shutdownFD: sys.shutdownFD,
		closeFD: func(fd int) error {
			r.closed = append(r.closed, fd)

			return sys.closeFD(fd)
		},
	}
}

// own closes the descriptor fd at the end of the test, and returns it.
func own(t *testing.T, fd int) int {
	t.Helper()

	f := os.NewFile(uintptr(fd), "test")
	t.Cleanup(func() { closeFile(t, f) })

	return fd
}

// listenFD makes a listening socket at path, and returns a descriptor that the
// test owns. The node stays.
func listenFD(t *testing.T, path string) int {
	t.Helper()

	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatalf("listen %s: %v", path, err)
	}

	l.SetUnlinkOnClose(false)

	f, err := l.File()
	if err != nil {
		t.Fatalf("file: %v", err)
	}

	t.Cleanup(func() {
		closeFile(t, f)
		closeListener(t, l)
	})

	return int(f.Fd())
}

// closeFile closes f and logs a failure other than a close that happened.
func closeFile(t *testing.T, f *os.File) {
	t.Helper()

	if err := f.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		t.Logf("close: %v", err)
	}
}

// closeListener closes l and logs a failure other than a close that happened.
func closeListener(t *testing.T, l *net.UnixListener) {
	t.Helper()

	if err := l.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Logf("close the listener: %v", err)
	}
}

// socketFD makes a socket of the kind and returns its descriptor.
func socketFD(t *testing.T, domain, kind int) int {
	t.Helper()

	fd, err := syscall.Socket(domain, kind, 0)
	if err != nil {
		t.Fatalf("socket: %v", err)
	}

	return own(t, fd)
}

// send is one send of the child: the data and the control data.
type send struct {
	data []byte
	oob  []byte
	// passcred asks the receiver for the credentials of each message, so that
	// SCM_CREDENTIALS reaches it.
	passcred bool
}

// msg returns a send with the data and the control data.
func msg(data, oob []byte) send {
	return send{data: data, oob: oob, passcred: false}
}

// letter returns the data byte of a message with no node report.
func letter() []byte { return []byte{'L'} }

// bound is a listener that the test bound as the child does: through the
// descriptor of the step directory, at /proc/self/fd/<fd>/helper.sock.
type bound struct {
	fd      int
	payload []byte
}

// bindThrough binds helper.sock in dir through an O_PATH descriptor of dir, sets
// its mode 0600, and returns the listener with the good payload of its node.
func bindThrough(t *testing.T, dir string) bound {
	t.Helper()

	dfd, err := syscall.Open(dir, oPath|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}

	t.Cleanup(func() {
		if cerr := syscall.Close(dfd); cerr != nil {
			t.Logf("close: %v", cerr)
		}
	})

	fd := listenFD(t, "/proc/self/fd/"+strconv.Itoa(dfd)+"/helper.sock")
	node := filepath.Join(dir, "helper.sock")

	if err = os.Chmod(node, 0o600); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	return bound{fd: fd, payload: payloadOf(t, node)}
}

// payloadOf returns the good payload for the node at path: L, the device and
// the inode.
func payloadOf(t *testing.T, path string) []byte {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no stat of the node")
	}

	p := []byte{stepchild.SocketPayload}
	p = binary.LittleEndian.AppendUint64(p, st.Dev)

	return binary.LittleEndian.AppendUint64(p, st.Ino)
}

// good returns the send of a good message about the node in dir.
func good(t *testing.T, dir string) send {
	t.Helper()

	b := bindThrough(t, dir)

	return msg(b.payload, syscall.UnixRights(b.fd))
}

// euid returns the user of the test process: the owner of each node.
func euid(t *testing.T) uint32 {
	t.Helper()

	uid, err := strconv.ParseUint(strconv.Itoa(os.Geteuid()), 10, 32)
	if err != nil {
		t.Fatalf("uid: %v", err)
	}

	return uint32(uid)
}

// refusalRow is one wrong message of the child. Its sends function builds the
// messages in the step directory dir. recvDir, when set, gives the directory
// that the launcher checks in place of dir; uid, when set, gives the user that
// the launcher expects as owner of the node.
type refusalRow struct {
	name    string
	sends   func(t *testing.T, dir string) []send
	recvDir func(t *testing.T, dir string) string
	uid     func(t *testing.T) uint32
}

// checks returns the directory and the owner that the launcher checks.
func (r refusalRow) checks(t *testing.T, dir string) (string, uint32) {
	t.Helper()

	recvDir, uid := dir, euid(t)
	if r.recvDir != nil {
		recvDir = r.recvDir(t, dir)
	}

	if r.uid != nil {
		uid = r.uid(t)
	}

	return recvDir, uid
}

// row returns a refusal row that the launcher checks in the step directory, as
// the user of the test.
func row(name string, sends func(t *testing.T, dir string) []send) refusalRow {
	return refusalRow{name: name, sends: sends, recvDir: nil, uid: nil}
}

// sendGood sends the good message about the node in dir.
func sendGood(t *testing.T, dir string) []send {
	t.Helper()

	return []send{good(t, dir)}
}

// refusalRows are the wrong messages of the child.
func refusalRows() []refusalRow {
	return slices.Concat([]refusalRow{
		row("two descriptors in one message", sendTwoDescriptors),
		row("two control messages", sendTwoControlMessages),
		row("a second message", sendSecondMessage),
		row("SCM_CREDENTIALS", sendCredentials),
		row("three descriptors, so the control data is cut", sendThreeDescriptors),
		row("no descriptor", func(*testing.T, string) []send { return []send{msg(letter(), nil)} }),
		row("an abstract name", sendAbstractName),
		row("an AF_INET socket", sendInetSocket),
		row("a SOCK_DGRAM socket", sendDatagramSocket),
		row("a socket that does not listen", sendNotListening),
		row("an unnamed socket", func(t *testing.T, dir string) []send {
			t.Helper()

			b := bindThrough(t, dir)

			return []send{msg(b.payload, syscall.UnixRights(socketFD(t, syscall.AF_UNIX, syscall.SOCK_STREAM)))}
		}),
		row("another sun_path", func(t *testing.T, dir string) []send {
			t.Helper()

			b := bindThrough(t, dir)

			return []send{msg(b.payload, syscall.UnixRights(listenFD(t, filepath.Join(dir, "other.sock"))))}
		}),
		row("the full path in place of a descriptor path", func(t *testing.T, dir string) []send {
			t.Helper()

			fd := listenFD(t, filepath.Join(dir, "helper.sock"))
			if err := os.Chmod(filepath.Join(dir, "helper.sock"), 0o600); err != nil {
				t.Fatalf("chmod: %v", err)
			}

			return []send{msg(payloadOf(t, filepath.Join(dir, "helper.sock")), syscall.UnixRights(fd))}
		}),
		row("a pipe", sendPipe),
	}, payloadRows())
}

// payloadRows are the wrong data of the message and the wrong node.
func payloadRows() []refusalRow {
	withPayload := func(change func(p []byte) []byte) func(t *testing.T, dir string) []send {
		return func(t *testing.T, dir string) []send {
			t.Helper()

			b := bindThrough(t, dir)

			return []send{msg(change(b.payload), syscall.UnixRights(b.fd))}
		}
	}

	return []refusalRow{
		row("a payload other than L", withPayload(func(p []byte) []byte { p[0] = 'X'; return p })),
		row("a payload of one byte", withPayload(func([]byte) []byte { return letter() })),
		row("a payload that is one byte short", withPayload(func(p []byte) []byte { return p[:len(p)-1] })),
		row("a payload that is one byte long", withPayload(func(p []byte) []byte { return append(p, 0) })),
		row("another inode in the report", withPayload(func(p []byte) []byte { p[9]++; return p })),
		row("another device in the report", withPayload(func(p []byte) []byte { p[1]++; return p })),
		row("a node that another socket replaced after the bind", sendSwappedNode),
		row("a node that is not a socket", sendFileNode),
		row("a regular file of mode 0600 that the report names", sendReportedFile),
		row("a node with the setuid bit", sendSetuidNode),
		row("a socket bound through a dot-dot path", sendDotDotBind),
		row("a node with the mode 0660", func(t *testing.T, dir string) []send {
			t.Helper()

			s := good(t, dir)
			// The row needs a mode that is wrong: add the group bits.
			mode := os.FileMode(0o600)
			mode |= 0o060

			err := os.Chmod(filepath.Join(dir, "helper.sock"), mode)
			if err != nil {
				t.Fatalf("chmod: %v", err)
			}

			return []send{s}
		}),
		{
			name:    "a node of another user",
			sends:   sendGood,
			recvDir: nil,
			uid:     func(t *testing.T) uint32 { t.Helper(); return euid(t) + 1 },
		},
		{name: "a link at the step directory", sends: sendGood, recvDir: linkTo, uid: nil},
	}
}

// linkTo makes a link that names dir, in a directory of its own, and returns it.
func linkTo(t *testing.T, dir string) string {
	t.Helper()

	link := filepath.Join(filepath.Dir(dir), filepath.Base(dir)+"-link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	return link
}

// sendSwappedNode binds a listener, then replaces the node with the node of
// another socket: the report names the first node.
func sendSwappedNode(t *testing.T, dir string) []send {
	t.Helper()

	s := good(t, dir)
	node := filepath.Join(dir, "helper.sock")

	if err := os.Remove(node); err != nil {
		t.Fatalf("remove: %v", err)
	}

	other := listenFD(t, node)
	_ = other

	if err := os.Chmod(node, 0o600); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	return []send{s}
}

// sendFileNode binds a listener, then replaces the node with a regular file.
func sendFileNode(t *testing.T, dir string) []send {
	t.Helper()

	s := good(t, dir)
	node := filepath.Join(dir, "helper.sock")

	if err := os.Remove(node); err != nil {
		t.Fatalf("remove: %v", err)
	}

	if err := os.WriteFile(node, nil, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	return []send{s}
}

// sendReportedFile binds a listener, replaces the node with a regular file of
// mode 0600, and reports the device and the inode of that file. The report
// matches the node, so only the check of the node type refuses it.
func sendReportedFile(t *testing.T, dir string) []send {
	t.Helper()

	b := bindThrough(t, dir)
	node := filepath.Join(dir, "helper.sock")

	if err := os.Remove(node); err != nil {
		t.Fatalf("remove: %v", err)
	}

	if err := os.WriteFile(node, nil, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	return []send{msg(payloadOf(t, node), syscall.UnixRights(b.fd))}
}

// sendSetuidNode sets the setuid bit on the good node. The permission bits
// stay 0600, so only the check of the special bits refuses it.
func sendSetuidNode(t *testing.T, dir string) []send {
	t.Helper()

	b := bindThrough(t, dir)

	if err := os.Chmod(filepath.Join(dir, "helper.sock"), 0o600|os.ModeSetuid); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	return []send{msg(b.payload, syscall.UnixRights(b.fd))}
}

// sendDotDotBind binds the socket at a name that reaches the step directory
// through dot-dot parts, and reports the real node. The node check passes, so
// only the check of the bound name refuses it.
func sendDotDotBind(t *testing.T, dir string) []send {
	t.Helper()

	name := "/proc/self/fd/../../../" + strings.TrimPrefix(dir, "/") + "/helper.sock"
	fd := listenFD(t, name)
	node := filepath.Join(dir, "helper.sock")

	if err := os.Chmod(node, 0o600); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	return []send{msg(payloadOf(t, node), syscall.UnixRights(fd))}
}

func sendTwoDescriptors(t *testing.T, dir string) []send {
	t.Helper()

	g := bindThrough(t, dir)
	b := listenFD(t, filepath.Join(dir, "b.sock"))

	return []send{msg(g.payload, syscall.UnixRights(g.fd, b))}
}

func sendTwoControlMessages(t *testing.T, dir string) []send {
	t.Helper()

	g := bindThrough(t, dir)
	b := listenFD(t, filepath.Join(dir, "b.sock"))

	return []send{msg(g.payload, bytes.Join([][]byte{syscall.UnixRights(g.fd), syscall.UnixRights(b)}, nil))}
}

func sendSecondMessage(t *testing.T, dir string) []send {
	t.Helper()

	a := good(t, dir)
	b := msg(letter(), syscall.UnixRights(listenFD(t, filepath.Join(dir, "b.sock"))))

	return []send{a, b}
}

func sendCredentials(t *testing.T, _ string) []send {
	t.Helper()

	info, err := os.Stat("/proc/self")
	if err != nil {
		t.Fatalf("stat: %v", err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no stat of /proc/self")
	}

	pid, err := strconv.ParseInt(strconv.Itoa(os.Getpid()), 10, 32)
	if err != nil {
		t.Fatalf("pid: %v", err)
	}

	cred := syscall.Ucred{Pid: int32(pid), Uid: st.Uid, Gid: st.Gid}

	return []send{{data: letter(), oob: syscall.UnixCredentials(&cred), passcred: true}}
}

func sendThreeDescriptors(t *testing.T, dir string) []send {
	t.Helper()

	g := bindThrough(t, dir)
	b := listenFD(t, filepath.Join(dir, "b.sock"))
	c := listenFD(t, filepath.Join(dir, "c.sock"))

	return []send{msg(g.payload, syscall.UnixRights(g.fd, b, c))}
}

func sendAbstractName(t *testing.T, _ string) []send {
	t.Helper()

	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: "@sq-step-user-" + strconv.Itoa(os.Getpid()), Net: "unix"})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	f, err := l.File()
	if err != nil {
		t.Fatalf("file: %v", err)
	}

	t.Cleanup(func() {
		closeFile(t, f)
		closeListener(t, l)
	})

	return []send{msg(letter(), syscall.UnixRights(int(f.Fd())))}
}

func sendInetSocket(t *testing.T, _ string) []send {
	t.Helper()

	fd := socketFD(t, syscall.AF_INET, syscall.SOCK_STREAM)
	if err := syscall.Listen(fd, 1); err != nil {
		t.Fatalf("listen: %v", err)
	}

	return []send{msg(letter(), syscall.UnixRights(fd))}
}

func sendDatagramSocket(t *testing.T, dir string) []send {
	t.Helper()

	fd := socketFD(t, syscall.AF_UNIX, syscall.SOCK_DGRAM)
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: filepath.Join(dir, "helper.sock")}); err != nil {
		t.Fatalf("bind: %v", err)
	}

	return []send{msg(letter(), syscall.UnixRights(fd))}
}

func sendNotListening(t *testing.T, dir string) []send {
	t.Helper()

	fd := socketFD(t, syscall.AF_UNIX, syscall.SOCK_STREAM)
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: filepath.Join(dir, "helper.sock")}); err != nil {
		t.Fatalf("bind: %v", err)
	}

	return []send{msg(letter(), syscall.UnixRights(fd))}
}

func sendPipe(t *testing.T, _ string) []send {
	t.Helper()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}

	t.Cleanup(func() {
		closeFile(t, r)
		closeFile(t, w)
	})

	return []send{msg(letter(), syscall.UnixRights(int(r.Fd())))}
}

// deliver sends each message on a new SOCK_SEQPACKET channel, closes the end of
// the child, and returns the end of the launcher.
func deliver(t *testing.T, sends []send) int {
	t.Helper()

	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("socketpair: %v", err)
	}

	own(t, fds[1])

	for _, s := range sends {
		// A credentials message reaches the launcher only with SO_PASSCRED.
		if s.passcred {
			if err = syscall.SetsockoptInt(fds[1], syscall.SOL_SOCKET, syscall.SO_PASSCRED, 1); err != nil {
				t.Fatalf("SO_PASSCRED: %v", err)
			}
		}

		if err = syscall.Sendmsg(fds[0], s.data, s.oob, nil, 0); err != nil {
			t.Fatalf("sendmsg: %v", err)
		}
	}

	if err = syscall.Close(fds[0]); err != nil {
		t.Fatalf("close the child end: %v", err)
	}

	return fds[1]
}

// TestReceivedListenerRefuses sends each wrong message of the child to the
// receive of the launcher. Each row expects ErrHelperSocket, and each
// descriptor that the launcher received is closed.
//
// Removal test: remove the SO_ACCEPTCONN check, and the row that does not
// listen passes. Remove the path comparison, and the rows of the abstract name,
// the unnamed socket and another path pass. Remove the close of the received
// descriptors, and each row fails its count of closed descriptors.
func TestReceivedListenerRefuses(t *testing.T) {
	t.Parallel()

	base := t.TempDir()

	for i, tt := range refusalRows() {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := shortDir(t, base, strconv.Itoa(i))

			var rec recorder

			recvDir, uid := tt.checks(t, dir)

			ln, err := rec.calls().receive(deliver(t, tt.sends(t, dir)), recvDir, uid)
			if ln != nil {
				t.Fatalf("listener = %v, want none", ln)
			}

			if !errors.Is(err, ErrHelperSocket) {
				t.Fatalf("error = %v, want ErrHelperSocket", err)
			}

			slices.Sort(rec.received)
			slices.Sort(rec.closed)

			if !slices.Equal(rec.received, rec.closed) {
				t.Fatalf("received %v, closed %v, want each received descriptor closed", rec.received, rec.closed)
			}
		})
	}
}

// TestReceivedListenerAccepts checks the good message: the report of the node
// and one listening socket that is bound through a directory descriptor.
func TestReceivedListenerAccepts(t *testing.T) {
	t.Parallel()

	dir := shortDir(t, t.TempDir(), "a")

	var rec recorder

	ln, err := rec.calls().receive(deliver(t, []send{good(t, dir)}), dir, euid(t))
	if err != nil || ln == nil {
		t.Fatalf("receive = %v, %v, want a listener", ln, err)
	}

	if err = ln.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if len(rec.closed) != 0 {
		t.Fatalf("closed %v, want none: the listener owns the descriptor", rec.closed)
	}
}

// shortDir makes the directory base/id, so that a socket path fits sun_path:
// a test gives the directory of its top-level test as base.
func shortDir(t *testing.T, base, id string) string {
	t.Helper()

	dir := filepath.Join(base, id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	return dir
}

// TestBoundThroughDescriptor checks the form of the bound name of the socket.
func TestBoundThroughDescriptor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
		want bool
	}{
		{"one digit", "/proc/self/fd/3/helper.sock", true},
		{"many digits", "/proc/self/fd/123/helper.sock", true},
		{"no number, the parts overlap", "/proc/self/fd/helper.sock", false},
		{"an empty number", "/proc/self/fd//helper.sock", false},
		{"a dot-dot path", "/proc/self/fd/3/../../x/helper.sock", false},
		{"a dot-dot number", "/proc/self/fd/../../../tmp/x/helper.sock", false},
		{"another prefix", "/tmp/3/helper.sock", false},
		{"another name at the end", "/proc/self/fd/3/helper.sockx", false},
		{"another prefix of the same length", "/tmp/aaaaaaaaa3/helper.sock", false},
		{"another directory of the same length", "/proc/self/xx/3/helper.sock", false},
		{"another name of the same length", "/proc/self/fd/3/evil00.sock", false},
		{"a letter in the number", "/proc/self/fd/3a/helper.sock", false},
		{"an empty name", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := boundThroughDescriptor(tt.path); got != tt.want {
				t.Fatalf("boundThroughDescriptor(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}
