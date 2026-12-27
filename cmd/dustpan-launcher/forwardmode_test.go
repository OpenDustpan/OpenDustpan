package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/run"
)

// makeShortDir makes a directory with a short path. The path of a Unix socket
// has a small limit, and the path of t.TempDir holds the name of the test.
func makeShortDir() (string, error) {
	dir, err := os.MkdirTemp("", "fw")
	if err != nil {
		return "", fmt.Errorf("make a directory: %w", err)
	}

	return dir, nil
}

// shortDir returns a new directory with a path that is short enough for a Unix
// socket.
func shortDir(t *testing.T) string {
	t.Helper()

	dir, err := makeShortDir()
	if err != nil {
		t.Fatalf("make the directory: %v", err)
	}

	t.Cleanup(func() {
		if rerr := os.RemoveAll(dir); rerr != nil {
			t.Errorf("remove the directory: %v", rerr)
		}
	})

	return dir
}

// serveSocket runs handle for each connection to a new socket and returns its
// path. The connection closes when handle returns.
func serveSocket(t *testing.T, handle func(net.Conn)) string {
	t.Helper()

	path := filepath.Join(shortDir(t), "p.sock")

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatalf("listen on the socket: %v", err)
	}

	var wg sync.WaitGroup

	wg.Go(func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}

			wg.Go(func() {
				handle(c)
				closeForTest(t, c)
			})
		}
	})

	t.Cleanup(func() {
		closeForTest(t, ln)
		wg.Wait()
	})

	return path
}

// closeForTest closes c, and fails the test for an error other than a second
// close.
func closeForTest(t *testing.T, c io.Closer) {
	t.Helper()

	if err := c.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Errorf("close: %v", err)
	}
}

// startForwarder runs a forwarder to socket and returns its address. It stops
// the forwarder at the end of the test and wants the exit code 0.
func startForwarder(t *testing.T, socket string) string {
	t.Helper()

	out := &lockedErr{mu: sync.Mutex{}, b: strings.Builder{}}

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(out, run.NewLogMask()))
	if err != nil {
		t.Fatalf("newForwarder: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	code := make(chan launcher.ExitCode, 1)

	go func() { code <- f.run(ctx) }()

	t.Cleanup(func() {
		cancel()

		if got := <-code; got != launcher.ExitOK {
			t.Errorf("the forwarder ended with %d, want 0:\n%s", got, out.String())
		}
	})

	return waitForProxyLine(t, out, "127.0.0.1:")
}

// dialForwarder opens one connection of a step.
func dialForwarder(t *testing.T, addr string) *net.TCPConn {
	t.Helper()

	var d net.Dialer

	c, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("dial the forwarder: %v", err)
	}

	t.Cleanup(func() { closeForTest(t, c) })

	tc, ok := c.(*net.TCPConn)
	if !ok {
		t.Fatalf("the connection is a %T", c)
	}

	return tc
}

// TestForwardModeRefusesHostileInput is the denial test of the command line of
// the forward mode.
//
// Guards under test: the IP literal check, the loopback check and the path
// check in newForwarder. When one is removed, its rows make a forwarder.
func TestForwardModeRefusesHostileInput(t *testing.T) {
	t.Parallel()

	const socket = "/dustpan/proxy.sock"

	for name, tt := range map[string]struct{ listen, socket string }{
		"each address":       {"0.0.0.0:3128", socket},
		"each IPv6 address":  {"[::]:3128", socket},
		"host name":          {"localhost:3128", socket},
		"public address":     {"192.0.2.10:3128", socket},
		"private address":    {"10.0.0.1:3128", socket},
		"mapped public":      {"[::ffff:192.0.2.10]:3128", socket},
		"no address":         {":3128", socket},
		"no port":            {"127.0.0.1", socket},
		"relative socket":    {"127.0.0.1:3128", "proxy.sock"},
		"socket with parent": {"127.0.0.1:3128", "/dustpan/../proxy.sock"},
		"abstract socket":    {"127.0.0.1:3128", "@proxy"},
	} {
		log := newLogger(io.Discard, run.NewLogMask())

		if _, err := newForwarder(tt.listen, tt.socket, log); !errors.Is(err, errForwarder) {
			t.Errorf("%s: newForwarder = %v, want errForwarder", name, err)
		}

		argv := []string{launcher.Binary, forwardModeName, "--listen", tt.listen, "--socket", tt.socket}
		if code := launchForward(argv, log); code != launcher.ExitUsage {
			t.Errorf("%s: launchForward = %d, want %d", name, code, launcher.ExitUsage)
		}
	}
}

// TestForwardModeRefusesHostilePorts is the denial test of the vsock port.
//
// Guards under test: the number check in newVsockForwarder, the limits in vsockPortAllowed, the
// loopback check for a vsock forwarder, and the rule of one target in ParseForwardFlags.
func TestForwardModeRefusesHostilePorts(t *testing.T) {
	t.Parallel()

	const listen = "127.0.0.1:3128"

	for name, tt := range map[string][]string{
		"zero":                 {"--listen", listen, "--vsock-port", "0"},
		"a privileged port":    {"--listen", listen, "--vsock-port", "1023"},
		"any port":             {"--listen", listen, "--vsock-port", "4294967295"},
		"the first reserved":   {"--listen", listen, "--vsock-port", "1073741824"},
		"the last reserved":    {"--listen", listen, "--vsock-port", "2147483647"},
		"above 32 bits":        {"--listen", listen, "--vsock-port", "4294968320"},
		"negative":             {"--listen", listen, "--vsock-port", "-1024"},
		"a plus sign":          {"--listen", listen, "--vsock-port", "+1024"},
		"a leading zero":       {"--listen", listen, "--vsock-port", "01024"},
		"a hexadecimal number": {"--listen", listen, "--vsock-port", "0x1000"},
		"a space":              {"--listen", listen, "--vsock-port", " 1024"},
		"another machine":      {"--listen", listen, "--vsock-port", "3:1024"},
		"a path":               {"--listen", listen, "--vsock-port", "/dustpan/proxy.sock"},
		"each address":         {"--listen", "0.0.0.0:3128", "--vsock-port", "1024"},
		"a host name":          {"--listen", "localhost:3128", "--vsock-port", "1024"},
		"two targets":          {"--listen", listen, "--vsock-port", "1024", "--socket", "/dustpan/proxy.sock"},
		"no target":            {"--listen", listen},
	} {
		argv := append([]string{launcher.Binary, forwardModeName}, tt...)
		if code := launchForward(argv, newLogger(io.Discard, run.NewLogMask())); code != launcher.ExitUsage {
			t.Errorf("%s: launchForward = %d, want %d", name, code, launcher.ExitUsage)
		}
	}

	for _, port := range []string{"1024", "1073741823", "2147483648", "4294967294"} {
		if _, err := newVsockForwarder(listen, port, newLogger(io.Discard, run.NewLogMask())); err != nil {
			t.Errorf("port %s = %v, want a forwarder", port, err)
		}
	}
}

// TestForwardModeNamesTheVsockPort checks that a vsock port that does not answer ends the
// forwarder before a step, with the port in the log.
func TestForwardModeNamesTheVsockPort(t *testing.T) {
	t.Parallel()

	out := &lockedErr{mu: sync.Mutex{}, b: strings.Builder{}}

	f, err := newVsockForwarder("127.0.0.1:0", "3128", newLogger(out, run.NewLogMask()))
	if err != nil {
		t.Fatal(err)
	}

	// The test does not connect to the host of the machine that runs it.
	f.connect = func(context.Context) (net.Conn, error) { return nil, syscall.ECONNRESET }

	if code := f.run(t.Context()); code != launcher.ExitSandbox {
		t.Errorf("run = %d, want %d", code, launcher.ExitSandbox)
	}

	if got := out.String(); !strings.Contains(got, "vsock_port=3128") ||
		strings.Contains(got, "the forwarder listens") {
		t.Errorf("log %q, want the failure with the port", got)
	}
}

// TestForwardModeFailsBeforeAStep checks that a forwarder with no job proxy
// behind the socket, or with an address in use, ends with the sandbox exit
// code, names what failed and never says that it listens.
func TestForwardModeFailsBeforeAStep(t *testing.T) {
	t.Parallel()

	var lc net.ListenConfig

	busy, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	defer closeForTest(t, busy)

	missing := filepath.Join(shortDir(t), "missing.sock")
	served := serveSocket(t, func(net.Conn) {})

	for name, tt := range map[string]struct{ listen, socket, want string }{
		"missing socket": {"127.0.0.1:0", missing, missing},
		"address in use": {busy.Addr().String(), served, busy.Addr().String()},
	} {
		out := &lockedErr{mu: sync.Mutex{}, b: strings.Builder{}}

		f, ferr := newForwarder(tt.listen, tt.socket, newLogger(out, run.NewLogMask()))
		if ferr != nil {
			t.Fatalf("%s: newForwarder: %v", name, ferr)
		}

		if code := f.run(t.Context()); code != launcher.ExitSandbox {
			t.Errorf("%s: run = %d, want %d", name, code, launcher.ExitSandbox)
		}

		if got := out.String(); !strings.Contains(got, tt.want) || strings.Contains(got, "the forwarder listens") {
			t.Errorf("%s: log %q, want the failure with %q", name, got, tt.want)
		}
	}
}

// TestForwardModeCarriesBothWays checks that a connection reaches the socket
// byte for byte, and that the end of one side still lets the other side send.
func TestForwardModeCarriesBothWays(t *testing.T) {
	t.Parallel()

	socket := serveSocket(t, func(c net.Conn) {
		in, err := io.ReadAll(c)
		if err != nil {
			return
		}

		if len(in) == 0 {
			return // The check of the socket at the start sends nothing.
		}

		if _, err = fmt.Fprintf(c, "got %d", len(in)); err != nil {
			t.Errorf("answer: %v", err)
		}
	})

	c := dialForwarder(t, startForwarder(t, socket))

	const size = 1 << 20

	if _, err := io.WriteString(c, strings.Repeat("x", size)); err != nil {
		t.Fatalf("write: %v", err)
	}

	if err := c.CloseWrite(); err != nil {
		t.Fatalf("end the write side: %v", err)
	}

	got, err := io.ReadAll(c)
	if err != nil || string(got) != fmt.Sprintf("got %d", size) {
		t.Errorf("answer = %q, %v; want the count of the bytes", got, err)
	}
}

// TestForwardModeStopEndsConnections checks that the end of the forwarder
// closes a connection that is open and idle.
func TestForwardModeStopEndsConnections(t *testing.T) {
	t.Parallel()

	socket := serveSocket(t, func(c net.Conn) {
		if _, err := io.Copy(io.Discard, c); err != nil {
			t.Logf("the read of the socket ended: %v", err)
		}
	})

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(io.Discard, run.NewLogMask()))
	if err != nil {
		t.Fatal(err)
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)

	go func() { served <- f.serve(ctx, ln) }()

	c := dialForwarder(t, ln.Addr().String())
	if _, err = io.WriteString(c, "x"); err != nil {
		t.Errorf("write: %v", err)
	}

	cancel()

	if err = <-served; err != nil {
		t.Errorf("serve = %v, want nil after the stop", err)
	}

	if _, err = c.Read(make([]byte, 1)); err == nil {
		t.Error("the connection of the step is still open")
	}
}

// TestForwardModeClosesWhenTheProxyIsGone checks that a job proxy that stops
// during a phase leaves no other way out: the connection of the step closes
// with no byte.
func TestForwardModeClosesWhenTheProxyIsGone(t *testing.T) {
	t.Parallel()

	socket := serveSocket(t, func(net.Conn) {})
	addr := startForwarder(t, socket)

	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}

	c := dialForwarder(t, addr)

	if n, err := c.Read(make([]byte, 1)); n != 0 || err == nil {
		t.Errorf("read = %d, %v; want a closed connection", n, err)
	}
}

// serveForwarder serves f on a new loopback address and returns the address.
// It stops f at the end of the test and wants no error.
func serveForwarder(t *testing.T, f *forwarder) string {
	t.Helper()

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	serveOn(t, f, ln)

	return ln.Addr().String()
}

// serveOn serves f on ln. It stops f at the end of the test and wants no error.
func serveOn(t *testing.T, f *forwarder, ln net.Listener) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)

	go func() { served <- f.serve(ctx, ln) }()

	t.Cleanup(func() {
		cancel()

		if serr := <-served; serr != nil {
			t.Errorf("serve = %v, want nil", serr)
		}
	})
}

// pipeStep is the side of the forwarder of a step. The connection has no buffer, so a write
// waits for as long as the step does not read.
type pipeStep struct{ net.Conn }

// CloseWrite does nothing: the step sees no end, and it keeps its side open.
func (pipeStep) CloseWrite() error { return nil }

// pipeSteps is a listener for connections with no buffer.
type pipeSteps struct {
	conns  chan net.Conn
	closed chan struct{}
	once   *sync.Once
}

func newPipeSteps() pipeSteps {
	return pipeSteps{conns: make(chan net.Conn), closed: make(chan struct{}), once: new(sync.Once)}
}

func (l pipeSteps) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l pipeSteps) Close() error {
	l.once.Do(func() { close(l.closed) })

	return nil
}

func (pipeSteps) Addr() net.Addr { return &net.UnixAddr{Name: "steps", Net: "unix"} }

// dial opens a connection of a step.
func (l pipeSteps) dial(t *testing.T) net.Conn {
	t.Helper()

	step, end := net.Pipe()
	t.Cleanup(func() { closeForTest(t, step) })

	l.conns <- pipeStep{end}

	return step
}

// readEcho reads one byte of c.
func readEcho(c net.Conn) error {
	if _, err := io.ReadFull(c, make([]byte, 1)); err != nil {
		return fmt.Errorf("read the echo: %w", err)
	}

	return nil
}

// countedConn is a connection to the job proxy that calls closed at its first close.
type countedConn struct {
	*net.UnixConn

	closed func()
}

func (c countedConn) Close() error {
	defer c.closed()

	if err := c.UnixConn.Close(); err != nil {
		return fmt.Errorf("close: %w", err)
	}

	return nil
}

// TestForwardModeLimitsConnections checks that a connection over the limit
// waits, and goes on when another connection ends: the job proxy never sees
// more connections at one time than the limit.
//
// The forwarder counts at its own side: it closes a connection before it gives the slot
// back. The job proxy can see that end after the next connection.
//
// Guard under test: the slots in serve. Without them, the job proxy sees all
// connections at one time.
func TestForwardModeLimitsConnections(t *testing.T) {
	t.Parallel()

	const limit = 2

	var (
		mu           sync.Mutex
		active, peak int
	)

	count := func(n int) {
		mu.Lock()
		defer mu.Unlock()

		active += n
		peak = max(peak, active)
	}

	socket := serveSocket(t, func(c net.Conn) {
		if _, err := io.Copy(c, c); err != nil {
			t.Logf("the echo ended: %v", err)
		}
	})

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(io.Discard, run.NewLogMask()))
	if err != nil {
		t.Fatal(err)
	}

	// Each connection moves, so none closes for another one.
	f.maxConns, f.stall = limit, time.Hour

	connect := f.connect
	f.connect = func(ctx context.Context) (net.Conn, error) {
		c, cerr := connect(ctx)
		if cerr != nil {
			return nil, cerr
		}

		uc, ok := c.(*net.UnixConn)
		if !ok {
			t.Errorf("the connection to the job proxy is a %T", c)

			return c, nil
		}

		count(1)

		return countedConn{UnixConn: uc, closed: sync.OnceFunc(func() { count(-1) })}, nil
	}

	addr := serveForwarder(t, f)
	conns := make([]*net.TCPConn, 0, 4*limit)

	for range cap(conns) {
		c := dialForwarder(t, addr)
		if _, err = io.WriteString(c, "x"); err != nil {
			t.Fatalf("write: %v", err)
		}

		conns = append(conns, c)
	}

	for i, c := range conns {
		if err = readEcho(c); err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}

		closeForTest(t, c)
	}

	mu.Lock()
	defer mu.Unlock()

	if peak != limit {
		t.Errorf("the forwarder had %d connections at one time, want %d", peak, limit)
	}
}

// errBrokenStep is the error of a connection of a step that broke.
var errBrokenStep = errors.New("the connection of the step broke")

// brokenRead is a connection of a step whose read side broke.
type brokenRead struct{ net.Conn }

func (brokenRead) Read([]byte) (int, error) { return 0, errBrokenStep }

// brokenWrite is a connection of a step whose write side broke.
type brokenWrite struct{ net.Conn }

func (brokenWrite) Write([]byte) (int, error) { return 0, errBrokenStep }

// TestForwardModeDrainsTheAnswer checks that a step whose send side failed
// still gets an answer that the job proxy sends after the failure.
//
// Guard under test: the drain time in carry. Without it, the answer is lost.
func TestForwardModeDrainsTheAnswer(t *testing.T) {
	t.Parallel()

	const answer = "HTTP/1.1 407 Proxy Authentication Required"

	socket := serveSocket(t, func(c net.Conn) {
		if _, err := io.Copy(io.Discard, c); err != nil {
			t.Logf("the read of the socket ended: %v", err)
		}

		if _, err := io.WriteString(c, answer); err != nil {
			t.Errorf("answer: %v", err)
		}
	})

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(io.Discard, run.NewLogMask()))
	if err != nil {
		t.Fatal(err)
	}

	step, inner := net.Pipe()
	defer closeForTest(t, step)

	go f.carry(t.Context(), newCarried(brokenRead{inner}, func() {}), newStalledConns(forwardStall))

	if got, rerr := io.ReadAll(step); rerr != nil || string(got) != answer {
		t.Errorf("the step reads %q, %v; want the answer", got, rerr)
	}
}

// TestForwardModeBoundsABrokenConnection checks that a connection with one
// broken side ends, also when the step and the job proxy keep it open.
//
// Guard under test: the call of failed in copyHalf. Without it, the connection
// never ends.
func TestForwardModeBoundsABrokenConnection(t *testing.T) {
	t.Parallel()

	socket := serveSocket(t, func(c net.Conn) {
		if _, err := io.WriteString(c, "x"); err != nil {
			t.Errorf("answer: %v", err)
		}

		if _, err := io.Copy(io.Discard, c); err != nil {
			t.Logf("the read of the socket ended: %v", err)
		}
	})

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(io.Discard, run.NewLogMask()))
	if err != nil {
		t.Fatal(err)
	}

	f.drain = 50 * time.Millisecond

	step, inner := net.Pipe()
	defer closeForTest(t, step)

	ended := make(chan struct{})

	go func() {
		f.carry(t.Context(), newCarried(brokenWrite{inner}, func() {}), newStalledConns(forwardStall))
		close(ended)
	}()

	// A connection that never ends holds the test until its time limit.
	<-ended
}

// noDeadline is a connection of a step that takes no deadline, and whose write
// side broke.
type noDeadline struct{ brokenWrite }

func (noDeadline) SetDeadline(time.Time) error { return errBrokenStep }

// TestForwardModeFreesTheSlotOfASilentStep checks that a connection ends when
// the job proxy closed its side and the step stays silent, and that a
// connection with a broken side that takes no deadline closes at once.
//
// Guards under test: the idle limit of the reads and of the writes in stepConn,
// and the close in bound when SetDeadline fails. Without one of them, its
// connection never ends.
func TestForwardModeFreesTheSlotOfASilentStep(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		handle func(net.Conn)
		wrap   func(net.Conn) net.Conn
	}{
		"silent step": {func(c net.Conn) { endAndRead(t, c) }, func(c net.Conn) net.Conn { return halfPipe{c} }},
		// The step never reads, so the write of the answer blocks.
		"step that does not read": {func(c net.Conn) {
			if _, err := io.WriteString(c, "x"); err != nil {
				t.Errorf("answer: %v", err)
			}
		}, func(c net.Conn) net.Conn { return halfPipe{c} }},
		"no deadline": {func(c net.Conn) { sendAndRead(t, c) }, func(c net.Conn) net.Conn { return noDeadline{brokenWrite{c}} }},
	} {
		log := newLogger(io.Discard, run.NewLogMask())

		f, err := newForwarder("127.0.0.1:0", serveSocket(t, tt.handle), log)
		if err != nil {
			t.Fatal(err)
		}

		f.idle, f.drain = 50*time.Millisecond, 50*time.Millisecond
		if name == "no deadline" {
			f.idle, f.drain = time.Hour, time.Hour
		}

		carryToItsEnd(t, f, tt.wrap)
	}
}

// endAndRead ends the write side of c, and reads until the other side ends.
func endAndRead(t *testing.T, c net.Conn) {
	t.Helper()

	hc, ok := c.(halfCloser)
	if !ok || hc.CloseWrite() != nil {
		t.Errorf("cannot end the write side of a %T", c)
	}

	readToEnd(t, c)
}

// sendAndRead writes one byte to c, and reads until the other side ends.
func sendAndRead(t *testing.T, c net.Conn) {
	t.Helper()

	if _, err := io.WriteString(c, "x"); err != nil {
		t.Errorf("answer: %v", err)
	}

	readToEnd(t, c)
}

func readToEnd(t *testing.T, c net.Conn) {
	t.Helper()

	if _, err := io.Copy(io.Discard, c); err != nil {
		t.Logf("the read of the socket ended: %v", err)
	}
}

// TestForwardModeClosesAnEndedConnection checks that a step cannot fill the forwarder with
// connections that the job proxy closed already, also when the step does not read their
// answers: the next connection comes through before the idle limit.
//
// Guards under test: the close in slot, and began in queuedConn.Write.
func TestForwardModeClosesAnEndedConnection(t *testing.T) {
	t.Parallel()

	// The step reads one byte, so a longer answer holds the write of the forwarder.
	for name, answer := range map[string]string{"an answer that the step reads": "x", "one that it does not read": "xx"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			socket := serveSocket(t, func(c net.Conn) {
				if _, err := io.WriteString(c, answer); err != nil {
					t.Errorf("answer: %v", err)
				}
			})

			f, err := newForwarder("127.0.0.1:0", socket, newLogger(io.Discard, run.NewLogMask()))
			if err != nil {
				t.Fatal(err)
			}

			f.maxConns, f.idle, f.stall = 2, time.Hour, 10*time.Millisecond

			steps := newPipeSteps()
			serveOn(t, f, steps)

			// The step never closes its side, so only the forwarder can free a slot.
			for i := range 3 * f.maxConns {
				if _, err = io.ReadFull(steps.dial(t), make([]byte, 1)); err != nil {
					t.Fatalf("connection %d gets no answer: %v", i, err)
				}
			}
		})
	}
}

// TestForwardModeFreesTheSlotAtOnce checks that the slot of a connection that the forwarder
// closes at the limit is free for the new one, also when the copies of the closed one did not
// end yet.
//
// Guards under test: free and the two closes in slot. Without free the new connection waits.
func TestForwardModeFreesTheSlotAtOnce(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f, err := newForwarder("127.0.0.1:0", "/proxy.sock", slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}

		step, stepEnd := net.Pipe()
		defer closeForTest(t, stepEnd)

		up, upEnd := net.Pipe()
		defer closeForTest(t, upEnd)

		slots := make(chan struct{}, 1)
		slots <- struct{}{}

		// No goroutine carries the connection, so only slot can free its slot.
		c := newCarried(step, func() { <-slots })
		c.up = up

		stalled := newStalledConns(forwardStall)
		stalled.add(c)

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		if !f.slot(ctx, slots, stalled) {
			t.Error("the new connection got no slot, want the slot of the closed one")
		}

		for name, side := range map[string]net.Conn{"step": step, "job proxy": up} {
			if err := side.SetDeadline(time.Time{}); !errors.Is(err, io.ErrClosedPipe) {
				t.Errorf("the side of the %s is open, want it closed", name)
			}
		}
	})
}

// endAnswers is a job proxy that ends its side of c. When the step sent "u" it still reads
// the upload, and sends a value to got for each byte.
func endAnswers(t *testing.T, c net.Conn, got chan<- struct{}) {
	t.Helper()

	kind := make([]byte, 1)
	if _, err := io.ReadFull(c, kind); err != nil {
		t.Errorf("read of the step: %v", err)

		return
	}

	if uc, ok := c.(*net.UnixConn); kind[0] == 'u' && ok && uc.CloseWrite() == nil {
		for readEcho(c) == nil {
			got <- struct{}{}
		}
	}
}

// TestForwardModeKeepsAnUpload checks which ended connection closes at the limit: the one
// whose step is silent, and not an older one that still sends.
//
// Guards under test: moved in queuedConn.Read, and the add in queuedConn.CloseWrite.
func TestForwardModeKeepsAnUpload(t *testing.T) {
	t.Parallel()

	got := make(chan struct{}, 2)
	socket := serveSocket(t, func(c net.Conn) { endAnswers(t, c, got) })

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(io.Discard, run.NewLogMask()))
	if err != nil {
		t.Fatal(err)
	}

	f.maxConns, f.idle = 2, time.Hour

	addr := serveForwarder(t, f)
	begin := func(kind string) net.Conn {
		c := dialForwarder(t, addr)
		if _, werr := io.WriteString(c, kind); werr != nil {
			t.Fatal(werr)
		}

		readToEnd(t, c)

		return c
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	upload := begin("u")
	silent := begin("s")

	for range 2 {
		if _, err = io.WriteString(upload, "x"); err != nil {
			t.Fatalf("the upload ended: %v", err)
		}

		select {
		case <-got:
		case <-ctx.Done():
			t.Fatal("the byte of the upload does not reach the job proxy")
		}

		closeForTest(t, begin("s"))
	}

	if _, err = io.WriteString(silent, "x"); err == nil {
		_, err = silent.Read(make([]byte, 1))
	}

	if err == nil {
		t.Error("the silent connection is open, want it closed")
	}
}

// resetConn is one side of a pipe that notes a reset before its close.
type resetConn struct {
	net.Conn

	reset, closed bool
}

func (c *resetConn) SetLinger(sec int) error {
	if c.closed {
		return net.ErrClosed
	}

	c.reset = sec == 0

	return nil
}

func (c *resetConn) Close() error {
	c.closed = true

	return nil
}

// fullForwarder is a forwarder with each slot taken. No goroutine carries the connections,
// so only slot can free one.
type fullForwarder struct {
	f       *forwarder
	slots   chan struct{}
	stalled *stalledConns
	steps   []*resetConn
	conns   []*carried
}

// newFullForwarder returns a forwarder with n connections, which are in no list yet.
func newFullForwarder(t *testing.T, n int) fullForwarder {
	t.Helper()

	f, err := newForwarder("127.0.0.1:0", "/proxy.sock", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}

	full := fullForwarder{
		f: f, slots: make(chan struct{}, n), stalled: newStalledConns(f.stall), steps: nil, conns: nil,
	}

	for range n {
		full.slots <- struct{}{}

		step := &resetConn{Conn: nil, reset: false, closed: false}
		c := newCarried(step, func() { <-full.slots })
		c.up = &resetConn{Conn: nil, reset: false, closed: false}
		full.steps, full.conns = append(full.steps, step), append(full.conns, c)
	}

	return full
}

// take takes a slot for a new connection, and returns the time that it waited.
func (full fullForwarder) take(t *testing.T) time.Duration {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()

	begin := full.stalled.now()

	if !full.f.slot(ctx, full.slots, full.stalled) {
		t.Fatal("a new connection got no slot in one hour")
	}

	return full.stalled.now().Sub(begin)
}

// writeInParts writes to the step of c until ctx ends. The step takes a part of its answer
// just before the end of the wait of a new connection.
func (full fullForwarder) writeInParts(ctx context.Context, c *carried) {
	for ctx.Err() == nil {
		full.stalled.began(c)
		sleep(ctx, full.f.stall-time.Millisecond)
		full.stalled.wrote(c)
	}
}

// closedByReset returns the number of the closed connections, and checks that each one of
// them closed with a reset.
func (full fullForwarder) closedByReset(t *testing.T) int {
	t.Helper()

	n := 0

	for _, step := range full.steps {
		if step.closed != step.reset {
			t.Error("a connection that wrote closed with a normal end, want a reset")
		}

		if step.closed {
			n++
		}
	}

	return n
}

// TestForwardModeClosesAnEndedConnectionFirst checks which connection closes at the limit:
// one that the job proxy ended, at once and with a normal end, and not a download with an
// older write.
//
// Guard under test: the order of the two lists in slot.
func TestForwardModeClosesAnEndedConnectionFirst(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		full := newFullForwarder(t, 2)
		full.stalled.began(full.conns[0])
		sleep(t.Context(), time.Minute)
		full.stalled.add(full.conns[1])

		if waited := full.take(t); waited != 0 {
			t.Errorf("the new connection waited %v, want no wait", waited)
		}

		if full.steps[0].closed || !full.steps[1].closed || full.steps[1].reset {
			t.Errorf("download closed: %v, ended connection closed: %v, reset: %v; want false, true, false",
				full.steps[0].closed, full.steps[1].closed, full.steps[1].reset)
		}
	})
}

// TestForwardModeBoundsTheWait checks the wait of new connections when each other one writes
// to a step that takes a part of its answer from time to time. Such a step must not hold a
// call of the launcher, also when it opened other connections before the call.
//
// Guards under test: the end of the wait in patience, its one start for all the new
// connections, its new start after a calm time, and the reset of the closed connection.
func TestForwardModeBoundsTheWait(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const conns = 20

		full := newFullForwarder(t, conns)
		ctx, cancel := context.WithCancel(t.Context())

		var wg sync.WaitGroup
		defer wg.Wait()
		defer cancel()

		for _, c := range full.conns {
			wg.Go(func() { full.writeInParts(ctx, c) })
		}

		synctest.Wait()

		var waited time.Duration
		for range conns / 2 {
			waited += full.take(t)
		}

		if waited != full.f.stall {
			t.Errorf("the new connections waited %v, want %v for all of them", waited, full.f.stall)
		}

		if n := full.closedByReset(t); n != conns/2 {
			t.Errorf("%d connections closed, want %d", n, conns/2)
		}

		sleep(t.Context(), forwardCalm+time.Second)

		if again := full.take(t); again != full.f.stall {
			t.Errorf("after a calm time the new connection waited %v, want %v", again, full.f.stall)
		}
	})
}

// TestForwardModeKeepsADownload checks that a write that ended leaves the queue, so that a
// connection with no write does not close.
//
// Guard under test: wrote in queuedConn.Write.
func TestForwardModeKeepsADownload(t *testing.T) {
	t.Parallel()

	step, inner := net.Pipe()
	defer closeForTest(t, step)
	defer closeForTest(t, inner)

	stalled := newStalledConns(forwardStall)
	conn := queuedConn{Conn: inner, c: newCarried(inner, func() {}), q: stalled}
	written := make(chan error, 1)

	go func() {
		_, err := conn.Write([]byte("x"))
		written <- err
	}()

	if err := errors.Join(readEcho(step), <-written); err != nil {
		t.Fatal(err)
	}

	if stalled.oldestWrite() != nil || stalled.oldestEnded() != nil {
		t.Error("a connection whose write ended stays in the queue")
	}
}

// TestForwardModeClosesAConnectionOnce checks that a connection that closed at the limit
// does not come into the queue again. A second close would free no slot, and the new
// connection would take another one down.
//
// Guard under test: gone in put.
func TestForwardModeClosesAConnectionOnce(t *testing.T) {
	t.Parallel()

	stalled := newStalledConns(forwardStall)
	c := newCarried(nil, func() {})
	stalled.add(c)

	if stalled.oldestEnded() != c {
		t.Fatal("the ended connection is not in the queue")
	}

	stalled.add(c)
	stalled.began(c)

	if stalled.oldestEnded() != nil || stalled.oldestWrite() != nil {
		t.Error("a closed connection is in the queue again")
	}
}

// queueAtEnd is the connection of a step that notes, at the end of its write side, which
// connection the queue would close.
type queueAtEnd struct {
	halfPipe

	stalled *stalledConns
	oldest  *carried
}

func (c *queueAtEnd) CloseWrite() error {
	c.oldest = c.stalled.oldestEnded()

	return c.halfPipe.CloseWrite()
}

// TestForwardModeQueuesBeforeTheEnd checks that a connection is in the queue before its step
// can see the end of the job proxy. If it came later, a new connection of the step could
// close one that still sends in its place.
//
// Guard under test: the add in queuedConn.CloseWrite.
func TestForwardModeQueuesBeforeTheEnd(t *testing.T) {
	t.Parallel()

	socket := serveSocket(t, func(c net.Conn) { endAndRead(t, c) })

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(io.Discard, run.NewLogMask()))
	if err != nil {
		t.Fatal(err)
	}

	f.idle = 50 * time.Millisecond

	step, inner := net.Pipe()
	defer closeForTest(t, step)

	stalled := newStalledConns(forwardStall)
	conn := &queueAtEnd{halfPipe: halfPipe{inner}, stalled: stalled, oldest: nil}
	c := newCarried(conn, func() {})

	f.carry(t.Context(), c, stalled)

	if conn.oldest != c {
		t.Error("the step sees the end before its connection is in the queue")
	}
}

// TestForwardModeWaitsForAnEnd checks that a connection that waits for a slot comes through
// when the job proxy ends another one, which the step keeps open.
//
// Guard under test: the wait for added in slot.
func TestForwardModeWaitsForAnEnd(t *testing.T) {
	t.Parallel()

	socket := serveSocket(t, func(c net.Conn) {
		if err := readEcho(c); err != nil {
			t.Errorf("read of the step: %v", err)
		}

		if _, err := io.WriteString(c, "x"); err != nil {
			t.Errorf("answer: %v", err)
		}
	})

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(io.Discard, run.NewLogMask()))
	if err != nil {
		t.Fatal(err)
	}

	// Only the signal of the queue can end the wait of the second connection.
	f.maxConns, f.idle, f.stall = 1, time.Hour, time.Hour

	addr := serveForwarder(t, f)
	first, second := dialForwarder(t, addr), dialForwarder(t, addr)

	for _, c := range []net.Conn{first, second} {
		if _, err = io.WriteString(c, "x"); err != nil {
			t.Fatal(err)
		}

		if err = readEcho(c); err != nil {
			t.Fatalf("a connection gets no answer: %v", err)
		}
	}
}

// deadlineConn records the deadlines that it gets, and reads and writes at
// once.
type deadlineConn struct {
	net.Conn

	all, reads, writes []time.Time
}

func (*deadlineConn) Read(p []byte) (int, error)  { return len(p), nil }
func (*deadlineConn) Write(p []byte) (int, error) { return len(p), nil }

func (c *deadlineConn) SetDeadline(at time.Time) error {
	c.all = append(c.all, at)

	return nil
}

func (c *deadlineConn) SetReadDeadline(at time.Time) error {
	c.reads = append(c.reads, at)

	return nil
}

func (c *deadlineConn) SetWriteDeadline(at time.Time) error {
	c.writes = append(c.writes, at)

	return nil
}

// TestStepConnRenewsItsLimits checks that each byte of a step starts the idle
// limit again, so that a long upload or download goes on, that a read has no
// limit before the job proxy ended its side, and that nothing moves the end of
// a connection with a failed copy.
func TestStepConnRenewsItsLimits(t *testing.T) {
	t.Parallel()

	inner := &deadlineConn{Conn: nil, all: nil, reads: nil, writes: nil}
	c := newStepConn(inner, time.Minute)
	buf := make([]byte, 1)

	use := func() {
		_, rerr := c.Read(buf)
		_, werr := c.Write(buf)

		if err := errors.Join(rerr, werr); err != nil {
			t.Fatal(err)
		}
	}

	use()
	use()

	if len(inner.reads) != 0 || len(inner.writes) != 2 {
		t.Fatalf("%d read and %d write limits, want 0 and 2", len(inner.reads), len(inner.writes))
	}

	if err := c.arm(); err != nil {
		t.Fatal(err)
	}

	use()
	use()

	if len(inner.reads) != 3 || len(inner.writes) != 4 {
		t.Fatalf("%d read and %d write limits after arm, want 3 and 4", len(inner.reads), len(inner.writes))
	}

	if err := c.end(time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}

	use()

	if len(inner.all) != 1 || len(inner.reads) != 3 || len(inner.writes) != 4 {
		t.Error("a read or a write moved the end of the connection")
	}
}

// brokenAccept is a listener whose first accept fails with err.
type brokenAccept struct {
	net.Listener

	err   error
	fails atomic.Int64
}

func (l *brokenAccept) Accept() (net.Conn, error) {
	if l.fails.Add(1) == 1 {
		return nil, &net.OpError{Op: "accept", Net: "tcp", Source: nil, Addr: nil, Err: l.err}
	}

	c, err := l.Listener.Accept()
	if err != nil {
		return nil, fmt.Errorf("accept: %w", err)
	}

	return c, nil
}

// TestForwardModeAcceptErrors checks that the forwarder goes on after an accept
// with no free file descriptor, also with one slot, and that it ends with any
// other error.
func TestForwardModeAcceptErrors(t *testing.T) {
	t.Parallel()

	f, err := newForwarder("127.0.0.1:0", serveSocket(t, func(c net.Conn) {
		if _, werr := io.WriteString(c, "x"); werr != nil {
			t.Errorf("answer: %v", werr)
		}
	}), newLogger(io.Discard, run.NewLogMask()))
	if err != nil {
		t.Fatal(err)
	}

	f.maxConns = 1

	for _, tt := range []struct {
		err  error
		ends bool
	}{{syscall.EMFILE, false}, {syscall.EBADF, true}} {
		var lc net.ListenConfig

		ln, lerr := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		if lerr != nil {
			t.Fatal(lerr)
		}

		ctx, cancel := context.WithCancel(t.Context())
		served := make(chan error, 1)

		go func() { served <- f.serve(ctx, &brokenAccept{Listener: ln, err: tt.err, fails: atomic.Int64{}}) }()

		if !tt.ends {
			c := dialForwarder(t, ln.Addr().String())
			if rerr := readEcho(c); rerr != nil {
				t.Errorf("the connection after %v: %v", tt.err, rerr)
			}

			cancel()
		}

		if serr := <-served; tt.ends != (serr != nil) {
			t.Errorf("serve after %v = %v, want an error: %v", tt.err, serr, tt.ends)
		}

		cancel()
	}
}

// halfPipe is a pipe that takes the end of its write side, as a TCP connection
// does.
type halfPipe struct{ net.Conn }

func (halfPipe) CloseWrite() error { return nil }

// carryToItsEnd carries one open connection of a silent step until it ends.
func carryToItsEnd(t *testing.T, f *forwarder, wrap func(net.Conn) net.Conn) {
	t.Helper()

	step, inner := net.Pipe()
	defer closeForTest(t, step)

	ended := make(chan struct{})

	stalled := newStalledConns(forwardStall)

	go func() {
		f.carry(t.Context(), newCarried(wrap(inner), func() {}), stalled)
		close(ended)
	}()

	// A connection that never ends holds the test until its time limit.
	<-ended

	if n := len(stalled.ended.at) + len(stalled.writing.at); n != 0 {
		t.Errorf("%d ended connections stay in the queue, want 0", n)
	}
}

// TestForwardModeLimits checks the limits that the forward mode runs with.
func TestForwardModeLimits(t *testing.T) {
	t.Parallel()

	f, err := newForwarder("127.0.0.1:0", "/dustpan/proxy.sock", newLogger(io.Discard, run.NewLogMask()))
	if err != nil {
		t.Fatal(err)
	}

	if f.maxConns != 1000 || f.drain != 5*time.Second || f.idle != 2*time.Minute ||
		f.stall != time.Second {
		t.Errorf("limits = %d, %v, %v, %v; want 1000, 5s, 2m, 1s", f.maxConns, f.drain, f.idle, f.stall)
	}
}

// TestProxyModeSocket runs the proxy mode on a Unix socket with the forwarder
// in front of it: a request with the credential reaches the rules of the
// claim, and one without it is refused. The stop removes the socket.
func TestProxyModeSocket(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("the job proxy refuses root; run the suite as a user of its own")
	}

	socket := filepath.Join(shortDir(t), "p.sock")

	opts, err := parseProxyArgv([]string{launcher.Binary, proxyModeName, proxyListenSocketFlag, socket})
	if err != nil {
		t.Fatalf("parseProxyArgv: %v", err)
	}

	out := &lockedErr{mu: sync.Mutex{}, b: strings.Builder{}}
	stop := make(chan struct{})
	code := make(chan launcher.ExitCode, 1)
	doc := proxyHandoffDoc(t)

	go func() {
		code <- proxyModeWith(opts, strings.NewReader(doc), out, newLogger(out, run.NewLogMask()), stop)
	}()

	waitForProxyLine(t, out, socket)

	addr := startForwarder(t, socket)

	for want, credential := range map[int]string{
		http.StatusProxyAuthRequired: "", http.StatusForbidden: proxyCredential,
	} {
		if got := connectStatus(t, addr, credential, "other.example.test:443"); got != want {
			t.Errorf("CONNECT through the forwarder = %d, want %d", got, want)
		}
	}

	close(stop)

	if got := <-code; got != launcher.ExitOK {
		t.Errorf("proxyModeWith = %d, want 0:\n%s", got, out.String())
	}

	if _, err = os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket is still there: %v", err)
	}
}

// TestProxyModeSocketRefusesHostilePaths is the denial test of the flag
// --listen-socket.
//
// Guard under test: CheckSocketPath in parseProxyArgv.
func TestProxyModeSocketRefusesHostilePaths(t *testing.T) {
	t.Parallel()

	dir := shortDir(t)
	file, link := filepath.Join(dir, "file"), filepath.Join(dir, "link")

	if err := errors.Join(os.WriteFile(file, nil, 0o600), os.Symlink(dir+"/target", link)); err != nil {
		t.Fatal(err)
	}

	for name, args := range map[string][]string{
		"relative":      {proxyListenSocketFlag, "p.sock"},
		"parent":        {proxyListenSocketFlag, dir + "/x/../p.sock"},
		"existing file": {proxyListenSocketFlag, file},
		"symbolic link": {proxyListenSocketFlag, link},
		"two listeners": {proxyListenSocketFlag, dir + "/p.sock", proxyListenFlag, "127.0.0.1:1"},
	} {
		argv := append([]string{launcher.Binary, proxyModeName}, args...)
		if _, err := parseProxyArgv(argv); !errors.Is(err, launcher.ErrUsage) {
			t.Errorf("%s: parseProxyArgv = %v, want ErrUsage", name, err)
		}
	}
}

// fullAccept is a listener with no free file descriptor.
type fullAccept struct{ calls atomic.Int64 }

func (l *fullAccept) Accept() (net.Conn, error) {
	l.calls.Add(1)

	return nil, syscall.EMFILE
}

func (*fullAccept) Close() error   { return nil }
func (*fullAccept) Addr() net.Addr { return &net.UnixAddr{Name: "test", Net: "unix"} }

// TestForwardModeWaitsAfterAcceptErrors checks that a lasting accept error makes
// neither a busy loop nor a flood of the log: the waits go up to one second.
func TestForwardModeWaitsAfterAcceptErrors(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f, err := newForwarder("127.0.0.1:0", "/dustpan/proxy.sock", newLogger(io.Discard, run.NewLogMask()))
		if err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()

		ln := &fullAccept{calls: atomic.Int64{}}
		if err = f.serve(ctx, ln); err != nil {
			t.Fatalf("serve = %v, want nil at the end of the context", err)
		}

		// 8 waits of less than one second, and then one try each second.
		if got := ln.calls.Load(); got < 60 || got > 68 {
			t.Errorf("%d accepts in one minute, want 60 to 68", got)
		}
	})
}

// someAccept is a listener that gives a connection after each nine errors.
type someAccept struct{ fullAccept }

func (l *someAccept) Accept() (net.Conn, error) {
	c, err := l.fullAccept.Accept()
	if l.calls.Load()%10 != 0 {
		return c, err
	}

	conn, peer := net.Pipe()
	if err = peer.Close(); err != nil {
		return nil, fmt.Errorf("close the peer: %w", err)
	}

	return conn, nil
}

// TestForwardModeAcceptResetsTheWait checks that a good accept starts the waits
// again from the shortest one.
//
// Guard under test: the reset of the wait in serve.
func TestForwardModeAcceptResetsTheWait(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		f, err := newForwarder("127.0.0.1:0", "/dustpan/proxy.sock", newLogger(io.Discard, run.NewLogMask()))
		if err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()

		ln := &someAccept{calls: atomic.Int64{}}
		if err = f.serve(ctx, ln); err != nil {
			t.Fatalf("serve = %v, want nil at the end of the context", err)
		}

		// Nine waits take about 2.3 seconds. With no reset, almost each wait
		// takes one second.
		if got := ln.calls.Load(); got < 200 {
			t.Errorf("%d accepts in one minute, want 200 or more", got)
		}
	})
}

// peerTextError is an error with a text of the peer.
type peerTextError struct {
	text string
	kind error
}

func (e *peerTextError) Error() string { return e.text }

func (e *peerTextError) Unwrap() error { return e.kind }

// quotedClose is a connection whose close fails with err.
type quotedClose struct{ err error }

func (q quotedClose) Close() error { return q.err }

// TestTheForwardModeLogIsMasked gives a token to each writer of the forward mode
// that can hold a value from outside. The mode learns no token itself, so the
// test gives the token to the mask.
func TestTheForwardModeLogIsMasked(t *testing.T) {
	t.Parallel()

	token := "dph_" + rand.Text()
	out := &lockedErr{mu: sync.Mutex{}, b: strings.Builder{}}
	log := maskedLogger(t, out, token)
	dir := shortDir(t)
	missing, served := filepath.Join(dir, "no-"+token), filepath.Join(dir, token)

	if err := os.Symlink(serveSocket(t, func(net.Conn) {}), served); err != nil {
		t.Fatal(err)
	}

	forward := func(socket string) *forwarder {
		f, err := newForwarder("127.0.0.1:0", socket, log)
		if err != nil {
			t.Fatalf("newForwarder: %v", err)
		}

		return f
	}

	for name, tt := range map[string]struct {
		write func()
		want  string
	}{
		"command line": {func() {
			launchForward([]string{launcher.Binary, forwardModeName, "--listen", token, "--socket", "/p"}, log)
		}, "read the command line"},
		"socket that does not answer": {func() { forward(missing).run(t.Context()) }, "does not answer"},
		"refused connection": {func() {
			step, peer := net.Pipe()
			forward(missing).carry(t.Context(), newCarried(step, func() {}), newStalledConns(forwardStall))
			closeForTest(t, peer)
		}, "refuse a connection"},
		"close": {func() {
			forward(served).closeQuiet(t.Context(), quotedClose{&peerTextError{token, nil}})
		}, "close a connection"},
	} {
		start := len(out.String())

		tt.write()

		checkMasked(t, name, out.String()[start:], token, tt.want)
	}

	// The start line names the socket. The mode ends when its context ends.
	start := len(out.String())
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan launcher.ExitCode, 1)

	go func() { done <- forward(served).run(ctx) }()

	waitForProxyLine(t, out, "127.0.0.1:")
	stop()
	<-done
	checkMasked(t, "start line", out.String()[start:], token, "the forwarder listens")

	// The accept error of a test listener holds the token.
	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	start = len(out.String())
	broken := &brokenAccept{Listener: ln, err: &peerTextError{token, syscall.EBADF}, fails: atomic.Int64{}}

	if serr := forward(served).serve(t.Context(), broken); serr == nil {
		t.Error("serve = nil, want the accept error")
	} else {
		log.ErrorContext(t.Context(), "the forwarder stopped", slog.Any("error", serr))
	}

	checkMasked(t, "accept error", out.String()[start:], token, "the forwarder stopped")
}

// checkMasked checks that the log got holds want and a mask, and not token.
func checkMasked(t *testing.T, name, got, token, want string) {
	t.Helper()

	if strings.Contains(got, token) || !strings.Contains(got, launcher.MaskText) || !strings.Contains(got, want) {
		t.Errorf("%s: the log holds the token, no mask or no %q: %s", name, want, got)
	}
}

// TestTheForwardModeWritesNoBytesOfAConnection runs the built binary. A step and
// the job proxy both send a token in bytes that are no valid HTTP message. The
// mode has no mask that knows it, and it copies the bytes with no reading.
func TestTheForwardModeWritesNoBytesOfAConnection(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skip("the start of the launcher needs Linux")
	}

	token := "dph_" + rand.Text()
	hostile := "HTTP/1.1 400 " + token + "\r\nContent-Length: 2\r\n" + token + "\r\n\r\n{}" + token
	out := &lockedErr{mu: sync.Mutex{}, b: strings.Builder{}}
	socket := serveSocket(t, func(c net.Conn) {
		if _, err := io.WriteString(c, hostile); err != nil {
			return
		}
	})

	cmd := command(buildLauncher(t), forwardModeName, "--listen", "127.0.0.1:0", "--socket", socket)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.Stderr = out

	if err := cmd.Start(); err != nil {
		t.Fatalf("start the launcher: %v", err)
	}

	c := dialForwarder(t, waitForProxyLine(t, out, "127.0.0.1:"))

	if _, err := io.WriteString(c, token+"\r\n\r\n"); err != nil {
		t.Errorf("send: %v", err)
	}

	// The job proxy closes with unread bytes, so the end of the answer can be a
	// reset. The log is what counts here.
	answer, err := io.ReadAll(c)
	t.Logf("the step read %d bytes: %v", len(answer), err)

	if err = cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Errorf("stop the launcher: %v", err)
	}

	if err = cmd.Wait(); err != nil {
		t.Errorf("the forward mode ended with %v, want exit code 0", err)
	}

	if got := out.String(); strings.Contains(got, token) || !strings.Contains(got, "the forwarder listens") {
		t.Errorf("standard error holds the token or no start line: %s", got)
	}
}
