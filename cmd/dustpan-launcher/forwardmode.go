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
	"strconv"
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
	// one time. It is above the 512 connections of one job proxy, so at the limit
	// there are connections that the job proxy ended, and the forwarder closes one of
	// those. It is below 1023, the limit of a Firecracker sandbox for its vsock device.
	forwardMaxConns = 1000
	// forwardDialTimeout is the longest wait for the job proxy to accept one
	// connection.
	forwardDialTimeout = 5 * time.Second
	// forwardDrain is the longest time that a connection stays open after one
	// of its copies failed. A job proxy that refuses a request answers and
	// closes while the step still sends, and the step must get that answer.
	forwardDrain = 5 * time.Second
	// forwardIdle is the longest time without a byte from a step after the job
	// proxy ended its side, and the longest time that a step takes no byte of
	// its answer. A tool can keep such a connection open, and it would hold its
	// slot. The job proxy has the same idle limit.
	forwardIdle = 2 * time.Minute
	// forwardStall is the time that new connections wait at the limit before the forwarder
	// closes one that still writes to its step. It is far below the limit of a call of the
	// launcher.
	forwardStall = time.Second
	// forwardCalm is the time without a wait at the limit after which forwardStall counts
	// again.
	forwardCalm = 10 * time.Second
	// forwardAcceptWait is the wait after the first temporary accept error. Each
	// further one in a series doubles it, up to forwardAcceptMax.
	forwardAcceptWait = 5 * time.Millisecond
	forwardAcceptMax  = time.Second
	// vsockMinPort is the first vsock port that a process with no privilege can use
	// on the host. vsockMaxPort is the last one: the next number means "any port".
	vsockMinPort = 1024
	vsockMaxPort = 1<<32 - 2
	// vsockReservedMin and vsockReservedMax limit the ports that Firecracker keeps for
	// the connections that the host opens. Firecracker 1.19 refuses a connection of a
	// guest to one. An earlier release can mix it up with a connection of the host.
	vsockReservedMin = 1 << 30
	vsockReservedMax = 1<<31 - 1
)

// errForwarder reports a forwarder that cannot be made from its command line.
var errForwarder = errors.New("the forwarder is not valid")

// forwarder carries the connections of the steps from a loopback address in
// the sandbox to the job proxy of the claim, over a Unix socket or a vsock port. It
// copies bytes and reads none of them: the job proxy checks the session credential
// and applies the rules. Only newForwarder and newVsockForwarder make one, so its
// address is always loopback.
type forwarder struct {
	listen netip.AddrPort
	// target names the way to the job proxy in the log.
	target slog.Attr
	// connect opens one connection to the job proxy.
	connect func(ctx context.Context) (net.Conn, error)
	// maxConns is the most connections at one time.
	maxConns int
	// drain is the longest time of a connection after one of its copies failed.
	drain time.Duration
	// idle is the longest silence of a step after the job proxy ended its side.
	idle time.Duration
	// stall is the time that new connections wait before a write to a step ends early.
	stall time.Duration
	log   *slog.Logger
}

// newForwarder checks the address and the path of a forwarder. The address is
// a loopback IP literal and a port, and the path is absolute and clean.
func newForwarder(listen, socket string, log *slog.Logger) (*forwarder, error) {
	ap, err := loopbackAddr(listen)
	if err != nil {
		return nil, err
	}

	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket {
		return nil, fmt.Errorf("%w: the socket %q is not an absolute path in its clean form", errForwarder, socket)
	}

	return forwarderTo(ap, slog.String("socket", socket), func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer

		return d.DialContext(ctx, "unix", socket)
	}, log), nil
}

// newVsockForwarder checks the address and the port of a forwarder that reaches the
// job proxy over a vsock port of the host. The port is a decimal number from
// vsockMinPort to vsockMaxPort that is not in the reserved range. No input selects
// another machine than the host.
func newVsockForwarder(listen, port string, log *slog.Logger) (*forwarder, error) {
	ap, err := loopbackAddr(listen)
	if err != nil {
		return nil, err
	}

	n, err := strconv.ParseUint(port, 10, 32)
	if err != nil || strconv.FormatUint(n, 10) != port || !vsockPortAllowed(n) {
		return nil, fmt.Errorf(
			"%w: the vsock port %q is not a number from %d to %d or from %d to %d",
			errForwarder, port, vsockMinPort, vsockReservedMin-1, uint32(vsockReservedMax+1), uint32(vsockMaxPort),
		)
	}

	vsockPort := uint32(n)

	return forwarderTo(ap, slog.Uint64("vsock_port", n), func(ctx context.Context) (net.Conn, error) {
		return dialVsock(ctx, vsockPort)
	}, log), nil
}

// vsockPortAllowed reports whether a guest can reach the vsock port n of the host.
func vsockPortAllowed(n uint64) bool {
	return n >= vsockMinPort && n <= vsockMaxPort && (n < vsockReservedMin || n > vsockReservedMax)
}

// forwarderTo returns the forwarder from ap to the job proxy that connect reaches.
func forwarderTo(
	ap netip.AddrPort, target slog.Attr, connect func(ctx context.Context) (net.Conn, error), log *slog.Logger,
) *forwarder {
	return &forwarder{
		listen: ap, target: target, connect: connect, maxConns: forwardMaxConns, drain: forwardDrain,
		idle: forwardIdle, stall: forwardStall, log: log,
	}
}

// loopbackAddr parses the address that a forwarder listens on.
func loopbackAddr(listen string) (netip.AddrPort, error) {
	ap, err := netip.ParseAddrPort(listen)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("%w: %q is not an IP address and a port", errForwarder, listen)
	}

	// Defense in depth: the sandbox has no interface but loopback. This check
	// stays so that a sandbox that has another interface by a fault never
	// offers the job proxy to a neighbor. It does not rely on the sandbox.
	if !ap.Addr().IsLoopback() {
		return netip.AddrPort{}, fmt.Errorf("%w: %q is not a loopback address", errForwarder, listen)
	}

	return ap, nil
}

// launchForward parses the command line of the forward mode and runs it until
// SIGTERM or SIGINT.
func launchForward(argv []string, log *slog.Logger) launcher.ExitCode {
	flags, err := launcher.ParseForwardFlags(argv[2:])
	if err != nil {
		log.Error("read the command line", slog.Any("error", err))

		return launcher.ExitUsage
	}

	var f *forwarder
	if flags.VsockPort != "" {
		f, err = newVsockForwarder(flags.Listen, flags.VsockPort, log)
	} else {
		f, err = newForwarder(flags.Listen, flags.Socket, log)
	}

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
			f.target, slog.Any("error", err))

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
		f.target,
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

	c, err := f.connect(ctx)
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
	stalled := newStalledConns(f.stall)
	wait := forwardAcceptWait

	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}

			if !temporaryAccept(err) {
				return fmt.Errorf("accept: %w", err)
			}

			f.log.WarnContext(
				ctx,
				"accept a connection of a step again after a wait",
				slog.Duration("wait", wait),
				slog.Any("error", err),
			)

			if !sleep(ctx, wait) {
				return nil
			}

			wait = min(wait+wait, forwardAcceptMax)

			continue
		}

		wait = forwardAcceptWait

		// The connection comes before its slot, so an open one closes only for a new one.
		if !f.slot(ctx, slots, stalled) {
			f.closeQuiet(ctx, c)

			return nil
		}

		wg.Go(func() {
			cc := newCarried(c, func() { <-slots })
			defer cc.free()

			f.carry(ctx, cc, stalled)
		})
	}
}

// slot takes a slot for a new connection. When none is free, it closes one that the job
// proxy ended: a step that keeps such connections open must not stop the calls of the
// launcher. When there is none, it waits for a short time and then closes the connection
// whose write to its step goes on for the longest time. It returns false when ctx ends first.
func (f *forwarder) slot(ctx context.Context, slots chan<- struct{}, stalled *stalledConns) bool {
	for {
		select {
		case slots <- struct{}{}:
			return true
		default:
		}

		// The slot is free at once, so one new connection closes one other at most.
		if c := stalled.oldestEnded(); c != nil {
			f.evict(ctx, c)

			continue
		}

		wait := stalled.patience()
		if wait <= 0 {
			if c := stalled.oldestWrite(); c != nil {
				f.log.WarnContext(ctx, "close a connection of a step that did not take its whole answer")
				resetOnClose(c.step)
				f.evict(ctx, c)

				continue
			}

			wait = stalled.stall
		}

		select {
		case slots <- struct{}{}:
			return true
		case <-stalled.added:
		case <-time.After(wait):
		case <-ctx.Done():
			return false
		}
	}
}

// evict closes both sides of c and frees its slot.
func (f *forwarder) evict(ctx context.Context, c *carried) {
	f.closeQuiet(ctx, c.step)
	f.closeQuiet(ctx, c.up)
	c.free()
}

// resetOnClose makes the close of a TCP connection a reset. The step then sees an error, and
// does not take a part of an answer for the whole one. A connection that is not TCP, or that
// closed already, needs no reset.
func resetOnClose(c net.Conn) {
	if tc, ok := c.(interface{ SetLinger(sec int) error }); ok {
		if err := tc.SetLinger(0); err != nil {
			return
		}
	}
}

// temporaryAccept reports whether a later accept can succeed after err. The end
// of the forwarder leaves the claim with no route, so one accept with no free
// file descriptor must not end it.
func temporaryAccept(err error) bool {
	for _, e := range []error{
		syscall.EMFILE, syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM, syscall.ECONNABORTED, syscall.EINTR,
	} {
		if errors.Is(err, e) {
			return true
		}
	}

	return false
}

// sleep waits for d. It returns false when ctx ends first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// carry copies one connection to the job proxy and back. When the job proxy
// does not answer, the connection of the step closes: there is no other way
// out. The end of ctx closes both sides. stalled holds the connection while it does not move.
func (f *forwarder) carry(ctx context.Context, c *carried, stalled *stalledConns) {
	step := c.step

	defer f.closeQuiet(ctx, step)
	defer stalled.end(c)

	up, err := f.dial(ctx)
	if err != nil {
		f.log.WarnContext(ctx, "refuse a connection of a step", slog.Any("error", err))

		return
	}

	defer f.closeQuiet(ctx, up)

	c.up = up

	closeBoth := func() {
		f.closeQuiet(ctx, step)
		f.closeQuiet(ctx, up)
	}

	unhook := context.AfterFunc(ctx, closeBoth)
	defer unhook()

	client := newStepConn(queuedConn{Conn: step, c: c, q: stalled}, f.idle)

	// A failed copy bounds the other one. A deadline that cannot be set closes
	// both sides, so no connection stays open with no bound.
	bound := func() {
		end := time.Now().Add(f.drain)
		if errors.Join(client.end(end), up.SetDeadline(end)) != nil {
			closeBoth()
		}
	}

	var wg sync.WaitGroup

	wg.Go(func() { copyHalf(up, client, bound) })
	wg.Go(func() {
		// The job proxy ended its side. The step can still send, but a silent
		// step must not hold the slot. A failed copy has its own, shorter limit.
		if copyHalf(client, up, bound) && client.arm() != nil {
			closeBoth()
		}
	})
	wg.Wait()
}

// stepConn is the connection of a step. Each write has an idle limit, because a
// step that does not read its answer would hold the slot. Each read has one
// after arm. No limit goes past the time of end.
type stepConn struct {
	net.Conn

	idle time.Duration

	mu    sync.Mutex
	armed bool
	last  time.Time
}

// newStepConn returns the connection c of a step with the idle limit idle.
func newStepConn(c net.Conn, idle time.Duration) *stepConn {
	return &stepConn{Conn: c, idle: idle, mu: sync.Mutex{}, armed: false, last: time.Time{}}
}

// Read implements net.Conn.
func (s *stepConn) Read(p []byte) (int, error) {
	if err := s.limitRead(); err != nil {
		return 0, err
	}

	return keepIO(s.Conn.Read(p))
}

// Write implements net.Conn.
func (s *stepConn) Write(p []byte) (int, error) {
	if err := s.limitWrite(); err != nil {
		return 0, err
	}

	return keepIO(s.Conn.Write(p))
}

// CloseWrite ends the write side of the step.
func (s *stepConn) CloseWrite() error {
	return closeWrite(s.Conn)
}

// closeWrite ends the write side of c.
func closeWrite(c net.Conn) error {
	hc, ok := c.(halfCloser)
	if !ok {
		return errors.ErrUnsupported
	}

	if err := hc.CloseWrite(); err != nil {
		return fmt.Errorf("end the write side: %w", err)
	}

	return nil
}

// arm starts the idle limit of the reads, also for a read that waits already.
func (s *stepConn) arm() error {
	s.mu.Lock()
	s.armed = true
	s.mu.Unlock()

	return s.limitRead()
}

// end sets the time at which each read and write ends. A later read or write
// does not move it.
func (s *stepConn) end(at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.last = at

	return limitErr(s.SetDeadline(at))
}

// limitRead sets the deadline of the next read.
func (s *stepConn) limitRead() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.armed || !s.last.IsZero() {
		return nil
	}

	return limitErr(s.SetReadDeadline(time.Now().Add(s.idle)))
}

// limitWrite sets the deadline of the next write.
func (s *stepConn) limitWrite() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.last.IsZero() {
		return nil
	}

	return limitErr(s.SetWriteDeadline(time.Now().Add(s.idle)))
}

// limitErr names the failure of a deadline.
func limitErr(err error) error {
	if err != nil {
		return fmt.Errorf("set the idle limit: %w", err)
	}

	return nil
}

// keepIO returns its arguments. The error of a connection keeps its identity,
// because io.Copy compares it with io.EOF.
func keepIO(n int, err error) (int, error) { return n, err }

// halfCloser is a connection that can end its write side alone.
type halfCloser interface {
	CloseWrite() error
}

// copyHalf copies src to dst until src ends, and then ends the write side of
// dst, so that a tunnel with one closed side still carries the other. It calls
// failed when the copy or the end of the write side fails, and reports whether
// both succeeded.
func copyHalf(dst, src net.Conn, failed func()) bool {
	_, err := io.Copy(dst, src)

	hc, ok := dst.(halfCloser)
	if !ok || hc.CloseWrite() != nil || err != nil {
		failed()

		return false
	}

	return true
}

// closeQuiet closes c, and logs an error other than a second close.
func (f *forwarder) closeQuiet(ctx context.Context, c io.Closer) {
	if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		f.log.WarnContext(ctx, "close a connection of the forwarder", slog.Any("error", err))
	}
}
