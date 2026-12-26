package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"opendustpan.org/opendustpan/pkg/launcher/run"
)

// unixListener listens on a new Unix socket. The tests of dialSocket use it, because a
// machine with no loopback device for vsock cannot connect to itself.
func unixListener(t *testing.T) (net.Listener, *unix.SockaddrUnix) {
	t.Helper()

	path := filepath.Join(shortDir(t), "p.sock")

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if cerr := ln.Close(); cerr != nil && !errors.Is(cerr, net.ErrClosed) {
			t.Errorf("close the listener: %v", cerr)
		}
	})

	return ln, &unix.SockaddrUnix{Name: path}
}

// TestDialSocketTakesADeadline checks that a connection of dialSocket takes a deadline,
// and that a second close is net.ErrClosed. TestForwardModeCarriesOverASocketConn checks
// the bytes and the end of each write side.
func TestDialSocketTakesADeadline(t *testing.T) {
	t.Parallel()

	_, addr := unixListener(t)

	c, err := dialSocket(t.Context(), unix.AF_UNIX, addr)
	if err != nil {
		t.Fatal(err)
	}

	if err = c.SetDeadline(time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}

	if _, err = c.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("read after the deadline = %v, want %v", err, os.ErrDeadlineExceeded)
	}

	if err = c.Close(); err != nil {
		t.Errorf("close = %v", err)
	}

	if err = c.Close(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("second close = %v, want %v", err, net.ErrClosed)
	}
}

// TestDialSocketFails checks that a connect with no listener fails with its cause.
//
// Guard under test: the error of the socket in connected.
func TestDialSocketFails(t *testing.T) {
	t.Parallel()

	missing := &unix.SockaddrUnix{Name: filepath.Join(shortDir(t), "none.sock")}
	if _, err := dialSocket(t.Context(), unix.AF_UNIX, missing); !errors.Is(err, syscall.ENOENT) {
		t.Errorf("a missing socket = %v, want %v", err, syscall.ENOENT)
	}

	// A TCP connect ends in the poller: port 1 of loopback has no listener.
	refused := &unix.SockaddrInet4{Port: 1, Addr: [4]byte{127, 0, 0, 1}}
	if _, err := dialSocket(t.Context(), unix.AF_INET, refused); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("a port with no listener = %v, want %v", err, syscall.ECONNREFUSED)
	}
}

// TestDialSocketEndsWithItsContext uses a socket that never connects.
//
// Guards under test: the end of ctx in waitConnected, and the close in finishConnect.
func TestDialSocketEndsWithItsContext(t *testing.T) {
	t.Parallel()

	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}

	c := &socketConn{File: os.NewFile(uintptr(fd), "socket")}

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()

	if err = c.finishConnect(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("finishConnect = %v, want %v", err, context.DeadlineExceeded)
	}

	if err = c.Close(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("close after a failed connect = %v, want %v: the descriptor is open", err, net.ErrClosed)
	}
}

// TestVsockAddressIsTheHost checks that the forwarder connects to the host only, and to
// the port of its command line.
//
// Guard under test: the constant context ID in hostAddr.
func TestVsockAddressIsTheHost(t *testing.T) {
	t.Parallel()

	const host = 2

	got := hostAddr(3128)
	if got.CID != host || got.Port != 3128 || got.Flags != 0 {
		t.Errorf("hostAddr = %d:%d with flags %d, want %d:3128 with no flags", got.CID, got.Port, got.Flags, host)
	}
}

// TestForwardModeCarriesOverASocketConn checks that the forwarder carries a request and
// its answer over a socketConn, with the end of each write side.
func TestForwardModeCarriesOverASocketConn(t *testing.T) {
	t.Parallel()

	path := serveSocket(t, func(c net.Conn) {
		// The answer comes only after the step ended its write side.
		got, err := io.ReadAll(c)
		if err != nil {
			t.Errorf("read the request: %v", err)
		}

		if _, err = io.WriteString(c, "answer to "+string(got)); err != nil {
			t.Errorf("answer: %v", err)
		}
	})

	f, err := newVsockForwarder("127.0.0.1:0", "3128", newLogger(io.Discard, run.NewLogMask()))
	if err != nil {
		t.Fatal(err)
	}

	f.connect = func(ctx context.Context) (net.Conn, error) {
		return dialSocket(ctx, unix.AF_UNIX, &unix.SockaddrUnix{Name: path})
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)

	go func() { served <- f.serve(ctx, ln) }()

	var d net.Dialer

	step, err := d.DialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	if _, err = io.WriteString(step, "request"); err != nil {
		t.Fatal(err)
	}

	if hc, ok := step.(halfCloser); !ok || hc.CloseWrite() != nil {
		t.Fatalf("cannot end the write side of a %T", step)
	}

	if got, rerr := io.ReadAll(step); rerr != nil || string(got) != "answer to request" {
		t.Errorf("answer = %q, %v, want answer to request", got, rerr)
	}

	cancel()

	if err = errors.Join(step.Close(), <-served); err != nil {
		t.Errorf("stop: %v", err)
	}
}
