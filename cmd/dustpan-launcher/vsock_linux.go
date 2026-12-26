package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// dialVsock connects to a vsock port of the host of the microVM.
func dialVsock(ctx context.Context, port uint32) (net.Conn, error) {
	return dialSocket(ctx, unix.AF_VSOCK, hostAddr(port))
}

// hostAddr returns the address of a vsock port of the host. The host is a constant, so
// no caller can select another machine.
func hostAddr(port uint32) *unix.SockaddrVM {
	return &unix.SockaddrVM{CID: unix.VMADDR_CID_HOST, Port: port, Flags: 0}
}

// dialSocket connects a stream socket of the domain to addr before the end of ctx. The
// net package has no vsock address.
func dialSocket(ctx context.Context, domain int, addr unix.Sockaddr) (net.Conn, error) {
	fd, err := unix.Socket(domain, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("make the socket: %w", err)
	}

	err = unix.Connect(fd, addr)
	if err != nil && !errors.Is(err, unix.EINPROGRESS) && !errors.Is(err, unix.EINTR) {
		return nil, errors.Join(fmt.Errorf("connect: %w", err), unix.Close(fd))
	}

	// The descriptor does not block, so the file uses the poller of the runtime and
	// takes deadlines.
	c := &socketConn{File: os.NewFile(uintptr(fd), "socket")}

	if err := c.finishConnect(ctx); err != nil {
		return nil, err
	}

	return c, nil
}

// socketConn is a connected stream socket that the net package does not know.
type socketConn struct{ *os.File }

// Close implements net.Conn. A second close is net.ErrClosed, as for each connection
// of the net package.
func (c *socketConn) Close() error {
	err := c.File.Close()
	if errors.Is(err, os.ErrClosed) {
		return net.ErrClosed
	}

	if err != nil {
		return fmt.Errorf("close the socket: %w", err)
	}

	return nil
}

// CloseWrite ends the write side of c.
func (c *socketConn) CloseWrite() error {
	raw, err := c.SyscallConn()
	if err != nil {
		return fmt.Errorf("read the socket: %w", err)
	}

	var shutErr error

	err = raw.Control(func(fd uintptr) { shutErr = unix.Shutdown(int(fd), unix.SHUT_WR) })
	if err = errors.Join(err, shutErr); err != nil {
		return fmt.Errorf("end the write side: %w", err)
	}

	return nil
}

// LocalAddr implements net.Conn.
func (*socketConn) LocalAddr() net.Addr { return socketAddr{} }

// RemoteAddr implements net.Conn.
func (*socketConn) RemoteAddr() net.Addr { return socketAddr{} }

// finishConnect waits until the connect of c ends, and closes c when it fails.
func (c *socketConn) finishConnect(ctx context.Context) error {
	if err := c.waitConnected(ctx); err != nil {
		return errors.Join(err, c.Close())
	}

	return nil
}

// waitConnected waits until the connect of c ends, or until ctx ends.
func (c *socketConn) waitConnected(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() {
		// A deadline that passed ends the wait. A file that takes none is closed. The
		// wait reports the error of ctx, so an error here changes nothing.
		if c.SetDeadline(time.Unix(1, 0)) != nil && c.Close() != nil {
			return
		}
	})

	raw, err := c.SyscallConn()
	if err != nil {
		stop()

		return fmt.Errorf("read the socket: %w", err)
	}

	var connErr error

	waitErr := raw.Write(func(fd uintptr) bool {
		var done bool

		done, connErr = connected(int(fd))

		return done
	})

	if !stop() {
		return fmt.Errorf("connect: %w", context.Cause(ctx))
	}

	if err = errors.Join(waitErr, connErr); err != nil {
		return fmt.Errorf("connect: %w", err)
	}

	return nil
}

// connected reports whether the connect of fd ended, and its error.
func connected(fd int) (bool, error) {
	code, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_ERROR)
	if err != nil {
		return true, fmt.Errorf("read the state of the socket: %w", err)
	}

	if code != 0 {
		return true, fmt.Errorf("the socket reports: %w", syscall.Errno(code))
	}

	// The poller can wake before the connect ends. Only a connected socket has a peer.
	_, err = unix.Getpeername(fd)

	return err == nil, nil
}

// socketAddr is the address of a socketConn. Nothing reads it.
type socketAddr struct{}

// Network implements net.Addr.
func (socketAddr) Network() string { return "vsock" }

// String implements net.Addr.
func (socketAddr) String() string { return "vsock" }
