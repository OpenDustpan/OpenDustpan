//go:build linux

package run

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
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

// letter returns the data byte of a good message.
func letter() []byte { return []byte{'L'} }

// refusalRow is one wrong message of the child. Its sends function builds the
// messages; want is the path that the launcher expects, and dir is a directory
// for other paths.
type refusalRow struct {
	name  string
	sends func(t *testing.T, dir, want string) []send
}

// refusalRows are the wrong messages of the child.
func refusalRows() []refusalRow {
	return []refusalRow{
		{"two descriptors in one message", sendTwoDescriptors},
		{"two control messages", sendTwoControlMessages},
		{"a second message", sendSecondMessage},
		{"SCM_CREDENTIALS", sendCredentials},
		{"three descriptors, so the control data is cut", sendThreeDescriptors},
		{"no descriptor", func(*testing.T, string, string) []send { return []send{msg(letter(), nil)} }},
		{"a payload other than L", func(t *testing.T, _, want string) []send {
			t.Helper()

			return []send{msg([]byte("X"), syscall.UnixRights(listenFD(t, want)))}
		}},
		{"a payload of two bytes", func(t *testing.T, _, want string) []send {
			t.Helper()

			return []send{msg([]byte("LL"), syscall.UnixRights(listenFD(t, want)))}
		}},
		{"an abstract name", sendAbstractName},
		{"an AF_INET socket", sendInetSocket},
		{"a SOCK_DGRAM socket", sendDatagramSocket},
		{"a socket that does not listen", sendNotListening},
		{"an unnamed socket", func(t *testing.T, _, _ string) []send {
			t.Helper()

			return []send{msg(letter(), syscall.UnixRights(socketFD(t, syscall.AF_UNIX, syscall.SOCK_STREAM)))}
		}},
		{"another sun_path", func(t *testing.T, dir, _ string) []send {
			t.Helper()

			return []send{msg(letter(), syscall.UnixRights(listenFD(t, filepath.Join(dir, "other.sock"))))}
		}},
		{"a pipe", sendPipe},
	}
}

func sendTwoDescriptors(t *testing.T, dir, want string) []send {
	t.Helper()

	a, b := listenFD(t, want), listenFD(t, filepath.Join(dir, "b.sock"))

	return []send{msg(letter(), syscall.UnixRights(a, b))}
}

func sendTwoControlMessages(t *testing.T, dir, want string) []send {
	t.Helper()

	a, b := listenFD(t, want), listenFD(t, filepath.Join(dir, "b.sock"))

	return []send{msg(letter(), bytes.Join([][]byte{syscall.UnixRights(a), syscall.UnixRights(b)}, nil))}
}

func sendSecondMessage(t *testing.T, dir, want string) []send {
	t.Helper()

	a := msg(letter(), syscall.UnixRights(listenFD(t, want)))
	b := msg(letter(), syscall.UnixRights(listenFD(t, filepath.Join(dir, "b.sock"))))

	return []send{a, b}
}

func sendCredentials(t *testing.T, _, _ string) []send {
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

func sendThreeDescriptors(t *testing.T, dir, want string) []send {
	t.Helper()

	a, b := listenFD(t, want), listenFD(t, filepath.Join(dir, "b.sock"))
	c := listenFD(t, filepath.Join(dir, "c.sock"))

	return []send{msg(letter(), syscall.UnixRights(a, b, c))}
}

func sendAbstractName(t *testing.T, _, _ string) []send {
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

func sendInetSocket(t *testing.T, _, _ string) []send {
	t.Helper()

	fd := socketFD(t, syscall.AF_INET, syscall.SOCK_STREAM)
	if err := syscall.Listen(fd, 1); err != nil {
		t.Fatalf("listen: %v", err)
	}

	return []send{msg(letter(), syscall.UnixRights(fd))}
}

func sendDatagramSocket(t *testing.T, _, want string) []send {
	t.Helper()

	fd := socketFD(t, syscall.AF_UNIX, syscall.SOCK_DGRAM)
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: want}); err != nil {
		t.Fatalf("bind: %v", err)
	}

	return []send{msg(letter(), syscall.UnixRights(fd))}
}

func sendNotListening(t *testing.T, _, want string) []send {
	t.Helper()

	fd := socketFD(t, syscall.AF_UNIX, syscall.SOCK_STREAM)
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: want}); err != nil {
		t.Fatalf("bind: %v", err)
	}

	return []send{msg(letter(), syscall.UnixRights(fd))}
}

func sendPipe(t *testing.T, _, _ string) []send {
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
			want := filepath.Join(dir, "helper.sock")

			var rec recorder

			ln, err := rec.calls().receive(deliver(t, tt.sends(t, dir, want)), want)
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

// TestReceivedListenerAccepts checks the good message: the byte L and one
// listening socket at the expected path.
func TestReceivedListenerAccepts(t *testing.T) {
	t.Parallel()

	dir := shortDir(t, t.TempDir(), "a")
	want := filepath.Join(dir, "helper.sock")
	fd := listenFD(t, want)

	var rec recorder

	ln, err := rec.calls().receive(deliver(t, []send{msg(letter(), syscall.UnixRights(fd))}), want)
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
