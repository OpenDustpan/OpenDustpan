package run

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// checkSocket checks the descriptor before its first use: AF_UNIX,
// SOCK_STREAM, listening, and bound through the descriptor of a directory:
// /proc/self/fd/<digits>/helper.sock. getsockname gives an abstract name with a
// leading "@" and an unnamed socket with an empty name, so the form check
// refuses both.
//
// Defense in depth: the check of the node (checkNode) refuses a socket in
// another place by device and inode, and the child refuses a link at the step
// directory. This check stays so that it does not rely on them.
func checkSocket(fd int) error {
	domain, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, soDomain)
	if err != nil || domain != syscall.AF_UNIX {
		return fmt.Errorf("%w: the socket is not of AF_UNIX (%d): %w", ErrHelperSocket, domain, errOrNil(err))
	}

	kind, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE)
	if err != nil || kind != syscall.SOCK_STREAM {
		return fmt.Errorf("%w: the socket is not of SOCK_STREAM (%d): %w", ErrHelperSocket, kind, errOrNil(err))
	}

	listening, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_ACCEPTCONN)
	if err != nil || listening != 1 {
		return fmt.Errorf("%w: the socket does not listen (%d): %w", ErrHelperSocket, listening, errOrNil(err))
	}

	addr, err := syscall.Getsockname(fd)
	if err != nil {
		return fmt.Errorf("%w: getsockname: %w", ErrHelperSocket, err)
	}

	unix, ok := addr.(*syscall.SockaddrUnix)
	if !ok || !boundThroughDescriptor(unix.Name) {
		return fmt.Errorf("%w: the socket is not bound through a directory descriptor of the child", ErrHelperSocket)
	}

	return nil
}

// boundThroughDescriptor reports whether name is /proc/self/fd/<digits>/helper.sock.
func boundThroughDescriptor(name string) bool {
	const prefix = "/proc/self/fd/"

	suffix := "/" + stepchild.HelperSocket

	if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) || len(name) <= len(prefix)+len(suffix) {
		return false
	}

	digits := name[len(prefix) : len(name)-len(suffix)]

	for _, c := range digits {
		if c < '0' || c > '9' {
			return false
		}
	}

	return true
}

// oPath is O_PATH of open(2): the std syscall package has no name for it.
const oPath = 0o10000000

// checkNode checks the node of the socket against the report of the child. It
// opens the step directory dir with no following of a link, reads the node
// helper.sock in it with no following of a link, and requires a socket with
// mode 0600 of the user uid, and the device and the inode that the child
// reported. It does not trust the report alone: the report only ties the
// descriptor to the node.
//
// Defense in depth: the child makes the same check of type, mode and owner; it
// does not rely on the child.
func checkNode(dir string, uid uint32, dev, ino uint64) error {
	fd, err := syscall.Open(dir, oPath|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("%w: open the directory of the step: %w", ErrHelperSocket, err)
	}

	defer func() {
		if cerr := syscall.Close(fd); cerr != nil {
			return
		}
	}()

	root, err := os.OpenRoot("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil {
		return fmt.Errorf("%w: open the directory of the step: %w", ErrHelperSocket, err)
	}

	defer closeRoot(root)

	info, err := root.Lstat(stepchild.HelperSocket)
	if err != nil {
		return fmt.Errorf("%w: stat the socket: %w", ErrHelperSocket, err)
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode().Type() != os.ModeSocket || info.Mode().Perm() != ownerFileMode ||
		info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 || st.Uid != uid {
		return fmt.Errorf("%w: the socket node has another type, owner or mode", ErrHelperSocket)
	}

	if st.Dev != dev || st.Ino != ino {
		return fmt.Errorf("%w: the socket node is not the node that the child bound", ErrHelperSocket)
	}

	return nil
}

// checkNodeOrOwner checks the socket that the child sent. When the launcher
// runs as the user uid, it checks the node in the step directory with
// checkNode. When uid is another user, the step directory has mode 0700 and
// belongs to that user, and the launcher has no capability that lets it search
// the directory, so it cannot stat the node. The launcher then checks the
// owner of the descriptor itself: the kernel gives a socket the user that made
// it, so this is the user of the child that bound the socket. The child checked
// the type, the mode and the owner of the node before it sent the descriptor.
// This is the rule for a step user, not a fallback after a failed check.
func checkNodeOrOwner(fd int, dir string, uid uint32, dev, ino uint64) error {
	self, err := effectiveUID()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrHelperSocket, err)
	}

	if self == uid {
		return checkNode(dir, uid, dev, ino)
	}

	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return fmt.Errorf("%w: stat the descriptor: %w", ErrHelperSocket, err)
	}

	if st.Uid != uid {
		return fmt.Errorf("%w: the socket belongs to another user than the step user", ErrHelperSocket)
	}

	return nil
}

// soDomain is the option SO_DOMAIN of Linux.
const soDomain = 0x27

// maxReceivedFDs is the number of descriptors that the control buffer holds.
// It is one more than the single descriptor that the child sends, so that an
// extra descriptor is seen and not lost.
const maxReceivedFDs = 2

// fdBytes is the size of one descriptor in a control message.
const fdBytes = 4

// receiveListener reads the one message of the step child from the channel fd
// and returns the listener in it. The message has the data PayloadLen bytes
// (the byte L, the device and the inode of the node) and one SCM_RIGHTS
// descriptor. The launcher refuses any other message, any second message, a
// descriptor that is not a listening stream socket of AF_UNIX, and a node in
// the step directory dir that is not the node of the report, a socket of the
// user uid with mode 0600. On each refusal it closes every descriptor that it
// received.
//
// The child has ended and the launcher has closed its copy of the child end
// before this call, so each message is queued and a read of an empty channel
// ends with no data.
func receiveListener(fd int, dir string, uid uint32) (*net.UnixListener, error) {
	return realSock().receive(fd, dir, uid)
}

// sockCalls holds the calls on a received descriptor that a test replaces. It
// is a struct of functions.
type sockCalls struct {
	recvmsg    func(fd int, p, oob []byte, flags int) (n, oobn, recvflags int, err error)
	shutdownFD func(fd int) error
	closeFD    func(fd int) error
}

// realSock returns the system calls.
func realSock() sockCalls {
	return sockCalls{
		recvmsg: func(fd int, p, oob []byte, flags int) (int, int, int, error) {
			n, oobn, recvflags, _, err := syscall.Recvmsg(fd, p, oob, flags)
			if err != nil {
				return n, oobn, recvflags, fmt.Errorf("recvmsg: %w", err)
			}

			return n, oobn, recvflags, nil
		},
		shutdownFD: func(fd int) error {
			if err := syscall.Shutdown(fd, syscall.SHUT_RDWR); err != nil {
				return fmt.Errorf("shutdown: %w", err)
			}

			return nil
		},
		closeFD: func(fd int) error {
			if err := syscall.Close(fd); err != nil {
				return fmt.Errorf("close: %w", err)
			}

			return nil
		},
	}
}

// receive is receiveListener with its calls.
func (c sockCalls) receive(fd int, dir string, uid uint32) (*net.UnixListener, error) {
	// One byte more than the good message, so that a longer message is seen.
	buf := make([]byte, stepchild.PayloadLen+1)
	oob := make([]byte, syscall.CmsgSpace(maxReceivedFDs*fdBytes))

	n, oobn, flags, err := c.recvmsg(fd, buf, oob, syscall.MSG_CMSG_CLOEXEC|syscall.MSG_DONTWAIT)
	if err != nil {
		return nil, fmt.Errorf("%w: receive: %w", ErrHelperSocket, err)
	}

	received, perr := parseMessage(oob[:oobn])
	if perr != nil {
		return nil, c.closeAll(received.fds, perr)
	}

	if err = checkMessage(n, buf, flags, received); err != nil {
		return nil, c.closeAll(received.fds, err)
	}

	if err = c.checkNoSecondMessage(fd); err != nil {
		return nil, c.closeAll(received.fds, err)
	}

	if err = checkSocket(received.fds[0]); err != nil {
		return nil, c.closeAll(received.fds, err)
	}

	dev := binary.LittleEndian.Uint64(buf[1:9])
	ino := binary.LittleEndian.Uint64(buf[9:stepchild.PayloadLen])

	if err = checkNodeOrOwner(received.fds[0], dir, uid, dev, ino); err != nil {
		return nil, c.closeAll(received.fds, err)
	}

	// adopt consumes the descriptor, also on a failure: no second close.
	return adopt(received.fds[0], closeOSFile)
}

// message is what the control buffer of one received message holds.
type message struct {
	fds   []int
	count int
	// rights is true when the one control message is SCM_RIGHTS on SOL_SOCKET.
	rights bool
}

// parseMessage reads the control messages. It returns the descriptors of every
// SCM_RIGHTS message, so that the caller closes them on a refusal.
func parseMessage(oob []byte) (message, error) {
	var m message

	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return m, fmt.Errorf("%w: control message: %w", ErrHelperSocket, err)
	}

	m.count = len(msgs)

	for i := range msgs {
		if msgs[i].Header.Level != syscall.SOL_SOCKET || msgs[i].Header.Type != syscall.SCM_RIGHTS {
			continue
		}

		fds, perr := syscall.ParseUnixRights(&msgs[i])
		m.fds = append(m.fds, fds...)

		if perr != nil {
			return m, fmt.Errorf("%w: descriptors: %w", ErrHelperSocket, perr)
		}
	}

	m.rights = m.count == 1 && len(m.fds) != 0

	return m, nil
}

// checkMessage checks the shape of the one message: no truncation, the data
// of PayloadLen bytes that starts with the byte L, one control message of SCM_RIGHTS with one descriptor.
func checkMessage(n int, buf []byte, flags int, m message) error {
	switch {
	case flags&(syscall.MSG_CTRUNC|syscall.MSG_TRUNC) != 0:
		return fmt.Errorf("%w: the message is truncated", ErrHelperSocket)
	case n != stepchild.PayloadLen || buf[0] != stepchild.SocketPayload:
		return fmt.Errorf(
			"%w: the data is not %d bytes that start with %c",
			ErrHelperSocket,
			stepchild.PayloadLen,
			stepchild.SocketPayload,
		)
	case m.count != 1 || !m.rights:
		return fmt.Errorf("%w: the control data is not one SCM_RIGHTS message", ErrHelperSocket)
	case len(m.fds) != 1:
		return fmt.Errorf("%w: the message holds %d descriptors, want 1", ErrHelperSocket, len(m.fds))
	default:
		return nil
	}
}

// checkNoSecondMessage reads the channel once more. The child has ended, so a
// message here is a second message, and the end of the channel is no data.
func (c sockCalls) checkNoSecondMessage(fd int) error {
	buf := make([]byte, maxReceivedFDs)
	oob := make([]byte, syscall.CmsgSpace(maxReceivedFDs*fdBytes))

	n, oobn, _, err := c.recvmsg(fd, buf, oob, syscall.MSG_CMSG_CLOEXEC|syscall.MSG_DONTWAIT)
	if err == nil && (n != 0 || oobn != 0) {
		// Close each descriptor of the second message.
		m, perr := parseMessage(oob[:oobn])

		return c.closeAll(m.fds, errors.Join(fmt.Errorf("%w: the child sent a second message", ErrHelperSocket), perr))
	}

	return nil
}

// closeAll shuts down and closes each descriptor in fds, and returns err, with
// the error of a failed shutdown or close added. The child keeps no copy of a
// descriptor after it ends, but another child of the launcher can hold one
// between its fork and its exec: the shutdown refuses a new connection to a
// received listener for each copy, and the close alone does not.
//
// A descriptor that is not a socket (ENOTSOCK) or a socket with no connection
// and no listen (ENOTCONN) accepts no connection: such a shutdown error is not
// added.
func (c sockCalls) closeAll(fds []int, err error) error {
	for _, fd := range fds {
		serr := c.shutdownFD(fd)
		if serr != nil && !errors.Is(serr, syscall.ENOTSOCK) && !errors.Is(serr, syscall.ENOTCONN) && err != nil {
			err = fmt.Errorf("%w (%w)", err, serr)
		}

		if cerr := c.closeFD(fd); cerr != nil && err != nil {
			err = fmt.Errorf("%w (%w)", err, cerr)
		}
	}

	return err
}

// closeOSFile closes f. adopt takes it as a parameter, so that a test can make
// the close fail.
func closeOSFile(f *os.File) error {
	if err := f.Close(); err != nil {
		return fmt.Errorf("close: %w", err)
	}

	return nil
}

// adopt makes a listener of the checked descriptor and closes the descriptor
// with closeFile. It consumes the descriptor, also when it fails.
func adopt(fd int, closeFile func(*os.File) error) (*net.UnixListener, error) {
	f := os.NewFile(uintptr(fd), "helper.sock")

	ln, err := net.FileListener(f)
	// FileListener duplicates the descriptor: close the original.
	cerr := closeFile(f)

	if err != nil {
		return nil, fmt.Errorf("%w: listener: %w", ErrHelperSocket, err)
	}

	unix, ok := ln.(*net.UnixListener)
	if !ok {
		return nil, joinClose(fmt.Errorf("%w: the listener is not a unix listener", ErrHelperSocket), ln)
	}

	if cerr != nil {
		if serr := stopListener(unix); serr != nil {
			return nil, fmt.Errorf("%w: close: %w (stop: %w)", ErrHelperSocket, cerr, serr)
		}

		return nil, fmt.Errorf("%w: close: %w", ErrHelperSocket, cerr)
	}

	// The node stays after the launcher closes the listener: the directory of
	// the step is removed with it.
	unix.SetUnlinkOnClose(false)

	return unix, nil
}

// newChannel makes the SOCK_SEQPACKET socketpair of a bind: the end of the step
// child, and the end of the launcher. Both close on exec.
func newChannel() (channelEnds, error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return channelEnds{}, fmt.Errorf("%w: make the channel: %w", ErrHelperSocket, err)
	}

	return channelEnds{
		child: os.NewFile(uintptr(fds[0]), "step-child-channel"),
		own:   os.NewFile(uintptr(fds[1]), "launcher-channel"),
	}, nil
}

// channelEnds are the two ends of the channel of a bind.
type channelEnds struct {
	child *os.File
	own   *os.File
}

// errOrNil returns err, or a fixed text when err is nil: the value of the
// option was wrong and the call had no error.
func errOrNil(err error) error {
	if err == nil {
		return errNoValue
	}

	return err
}

// errNoValue is the cause of a wrong option value when the call had no error.
var errNoValue = errors.New("the option has another value")

// shutdownListener shuts down the socket of l for reads and writes. Linux then
// refuses each new connection to the socket, also while another process holds
// a copy of its descriptor.
func shutdownListener(l *net.UnixListener) error {
	raw, err := l.SyscallConn()
	if err != nil {
		return fmt.Errorf("shut down the listener: %w", err)
	}

	var serr error

	err = raw.Control(func(fd uintptr) {
		serr = syscall.Shutdown(int(fd), syscall.SHUT_RDWR)
	})
	if err != nil {
		return fmt.Errorf("shut down the listener: %w", err)
	}

	if serr != nil {
		return fmt.Errorf("shut down the listener: %w", serr)
	}

	return nil
}
