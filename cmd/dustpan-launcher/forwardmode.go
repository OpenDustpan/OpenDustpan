package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// forwardModeName is the name of the forward mode in the command line of the
// binary.
const forwardModeName = "forward"

const (
	// forwardMaxConns is the most connections that the forwarder carries at
	// one time. The next connection waits in the queue of the listener.
	forwardMaxConns = 256
	// forwardDialTimeout is the longest wait for the job proxy to accept one
	// connection.
	forwardDialTimeout = 5 * time.Second
	// forwardDrain is the longest time that a connection stays open after one
	// of its copies failed. A job proxy that refuses a request answers and
	// closes while the step still sends, and the step must get that answer.
	forwardDrain = 5 * time.Second
)

// errForwarder reports a forwarder that cannot be made from its command line.
var errForwarder = errors.New("the forwarder is not valid")

// forwarder carries the connections of the steps from a loopback address in
// the sandbox to the socket of the job proxy of the claim. It copies bytes and
// reads none of them: the job proxy checks the session credential and applies
// the rules. Only newForwarder makes one, so its address is always loopback.
type forwarder struct {
	listen netip.AddrPort
	socket string
	// maxConns is the most connections at one time.
	maxConns int
	// drain is the longest time of a connection after one of its copies failed.
	drain time.Duration
	log   *slog.Logger
}

// newForwarder checks the address and the path of a forwarder. The address is
// a loopback IP literal and a port, and the path is absolute and clean.
func newForwarder(listen, socket string, log *slog.Logger) (*forwarder, error) {
	ap, err := netip.ParseAddrPort(listen)
	if err != nil {
		return nil, fmt.Errorf("%w: %q is not an IP address and a port", errForwarder, listen)
	}

	// Defense in depth: the sandbox has no interface but loopback. This check
	// stays so that a sandbox that has another interface by a fault never
	// offers the job proxy to a neighbor. It does not rely on the sandbox.
	if !ap.Addr().IsLoopback() {
		return nil, fmt.Errorf("%w: %q is not a loopback address", errForwarder, listen)
	}

	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket {
		return nil, fmt.Errorf("%w: the socket %q is not an absolute path in its clean form", errForwarder, socket)
	}

	return &forwarder{
		listen: ap, socket: socket, maxConns: forwardMaxConns, drain: forwardDrain, log: log,
	}, nil
}

// launchForward parses the command line of the forward mode and runs it until
// SIGTERM or SIGINT.
func launchForward(argv []string, log *slog.Logger) launcher.ExitCode {
	flags, err := launcher.ParseForwardFlags(argv[2:])
	if err != nil {
		log.Error("read the command line", slog.Any("error", err))

		return launcher.ExitUsage
	}

	f, err := newForwarder(flags.Listen, flags.Socket, log)
	if err != nil {
		log.Error("read the command line", slog.Any("error", err))

		return launcher.ExitUsage
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	return f.run(ctx)
}

// run checks that the job proxy answers on the socket, listens on the loopback
// address, writes one line with the bound address, and carries connections
// until ctx ends. The sandbox adapter starts the first step only after that
// line, so a missing socket or an address in use ends the claim before a step.
func (f *forwarder) run(ctx context.Context) launcher.ExitCode {
	c, err := f.dial(ctx)
	if err != nil {
		f.log.ErrorContext(ctx, "the proxy socket does not answer, so no step runs",
			slog.String("socket", f.socket), slog.Any("error", err))

		return launcher.ExitSandbox
	}

	if err = c.Close(); err != nil {
		f.log.ErrorContext(ctx, "close the check of the proxy socket", slog.Any("error", err))

		return launcher.ExitSandbox
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(ctx, "tcp", f.listen.String())
	if err != nil {
		f.log.ErrorContext(ctx, "the forwarder cannot listen, so no step runs",
			slog.String("listen", f.listen.String()), slog.Any("error", err))

		return launcher.ExitSandbox
	}

	f.log.InfoContext(
		ctx,
		"the forwarder listens",
		slog.String("addr", ln.Addr().String()),
		slog.String("socket", f.socket),
	)

	if err = f.serve(ctx, ln); err != nil {
		f.log.ErrorContext(ctx, "the forwarder stopped", slog.Any("error", err))

		return launcher.ExitInternal
	}

	return launcher.ExitOK
}

// dial opens one connection to the job proxy.
func (f *forwarder) dial(ctx context.Context) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, forwardDialTimeout)
	defer cancel()

	var d net.Dialer

	c, err := d.DialContext(ctx, "unix", f.socket)
	if err != nil {
		return nil, fmt.Errorf("connect to the proxy socket: %w", err)
	}

	return c, nil
}

// serve carries each connection of ln until ctx ends, and waits for the end of
// each one. The end of ctx is no error.
func (f *forwarder) serve(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	unhook := context.AfterFunc(ctx, func() { f.closeQuiet(ctx, ln) })

	var wg sync.WaitGroup

	defer func() {
		cancel()
		unhook()
		f.closeQuiet(ctx, ln)
		wg.Wait()
	}()

	slots := make(chan struct{}, f.maxConns)

	for {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			return nil
		}

		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}

			return fmt.Errorf("accept: %w", err)
		}

		wg.Go(func() {
			defer func() { <-slots }()

			f.carry(ctx, c)
		})
	}
}

// carry copies one connection to the job proxy and back. When the job proxy
// does not answer, the connection of the step closes: there is no other way
// out. The end of ctx closes both sides.
func (f *forwarder) carry(ctx context.Context, step net.Conn) {
	defer f.closeQuiet(ctx, step)

	up, err := f.dial(ctx)
	if err != nil {
		f.log.WarnContext(ctx, "refuse a connection of a step", slog.Any("error", err))

		return
	}

	defer f.closeQuiet(ctx, up)

	closeBoth := func() {
		f.closeQuiet(ctx, step)
		f.closeQuiet(ctx, up)
	}

	unhook := context.AfterFunc(ctx, closeBoth)
	defer unhook()

	// A failed copy bounds the other one. A deadline that cannot be set closes
	// both sides, so no connection stays open with no bound.
	bound := func() {
		end := time.Now().Add(f.drain)
		if errors.Join(step.SetDeadline(end), up.SetDeadline(end)) != nil {
			closeBoth()
		}
	}

	var wg sync.WaitGroup

	wg.Go(func() { copyHalf(up, step, bound) })
	wg.Go(func() { copyHalf(step, up, bound) })
	wg.Wait()
}

// halfCloser is a connection that can end its write side alone.
type halfCloser interface {
	CloseWrite() error
}

// copyHalf copies src to dst until src ends, and then ends the write side of
// dst, so that a tunnel with one closed side still carries the other. It calls
// failed when the copy or the end of the write side fails.
func copyHalf(dst, src net.Conn, failed func()) {
	_, err := io.Copy(dst, src)

	hc, ok := dst.(halfCloser)
	if !ok || hc.CloseWrite() != nil || err != nil {
		failed()
	}
}

// closeQuiet closes c, and logs an error other than a second close.
func (f *forwarder) closeQuiet(ctx context.Context, c io.Closer) {
	if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		f.log.WarnContext(ctx, "close a connection of the forwarder", slog.Any("error", err))
	}
}
