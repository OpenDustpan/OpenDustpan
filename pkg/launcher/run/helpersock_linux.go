package run

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"

	"opendustpan.org/opendustpan/pkg/launcher/stepchild"
)

// checkSocket checks the descriptor before its first use: AF_UNIX,
// SOCK_STREAM, listening, and bound to the path want. getsockname gives an
// abstract name with a leading "@" and an unnamed socket with an empty name, so
// the comparison with the absolute path want refuses both.
func checkSocket(fd int, want string) error {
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
	if !ok || unix.Name != want {
		return fmt.Errorf("%w: the socket is not bound to the path of the step", ErrHelperSocket)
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
// and returns the listener in it. The message has the data byte L and one
// SCM_RIGHTS descriptor. The launcher refuses any other message, any second
// message, and a descriptor that is not a listening stream socket of AF_UNIX
// that is bound to want. On each refusal it closes every descriptor that it
// received.
//
// The child has ended and the launcher has closed its copy of the child end
// before this call, so each message is queued and a read of an empty channel
// ends with no data.
func receiveListener(fd int, want string) (*net.UnixListener, error) {
	return realSock().receive(fd, want)
}

// sockCalls holds the calls on a received descriptor that a test replaces. It
// is a struct of functions.
type sockCalls struct {
	recvmsg func(fd int, p, oob []byte, flags int) (n, oobn, recvflags int, err error)
	closeFD func(fd int) error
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
		closeFD: func(fd int) error {
			if err := syscall.Close(fd); err != nil {
				return fmt.Errorf("close: %w", err)
			}

			return nil
		},
	}
}

// receive is receiveListener with its calls.
func (c sockCalls) receive(fd int, want string) (*net.UnixListener, error) {
	buf := make([]byte, maxReceivedFDs)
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

	if err = checkSocket(received.fds[0], want); err != nil {
		return nil, c.closeAll(received.fds, err)
	}

	// adopt consumes the descriptor, also on a failure: no second close.
	return adopt(received.fds[0])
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
// byte L, one control message of SCM_RIGHTS with one descriptor.
func checkMessage(n int, buf []byte, flags int, m message) error {
	switch {
	case flags&(syscall.MSG_CTRUNC|syscall.MSG_TRUNC) != 0:
		return fmt.Errorf("%w: the message is truncated", ErrHelperSocket)
	case n != 1 || buf[0] != stepchild.SocketPayload:
		return fmt.Errorf("%w: the data is not the single byte %c", ErrHelperSocket, stepchild.SocketPayload)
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

// closeAll closes each descriptor in fds and returns err, with the error of a
// failed close added.
func (c sockCalls) closeAll(fds []int, err error) error {
	for _, fd := range fds {
		if cerr := c.closeFD(fd); cerr != nil && err != nil {
			err = fmt.Errorf("%w (%w)", err, cerr)
		}
	}

	return err
}

// adopt makes a listener of the checked descriptor and closes the descriptor.
// It consumes the descriptor, also when it fails.
func adopt(fd int) (*net.UnixListener, error) {
	f := os.NewFile(uintptr(fd), "helper.sock")

	ln, err := net.FileListener(f)
	// FileListener duplicates the descriptor: close the original.
	cerr := f.Close()

	if err != nil {
		return nil, fmt.Errorf("%w: listener: %w", ErrHelperSocket, err)
	}

	unix, ok := ln.(*net.UnixListener)
	if !ok {
		return nil, joinClose(fmt.Errorf("%w: the listener is not a unix listener", ErrHelperSocket), ln)
	}

	if cerr != nil {
		return nil, joinClose(fmt.Errorf("%w: close: %w", ErrHelperSocket, cerr), ln)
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
