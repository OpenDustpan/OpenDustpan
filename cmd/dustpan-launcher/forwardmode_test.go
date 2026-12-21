package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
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

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(out))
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

// dialForwarder opens one connection of a step with a deadline.
func dialForwarder(t *testing.T, addr string) *net.TCPConn {
	t.Helper()

	var d net.Dialer

	c, err := d.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("dial the forwarder: %v", err)
	}

	t.Cleanup(func() { closeForTest(t, c) })

	if err = c.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatalf("set the deadline: %v", err)
	}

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
		if _, err := newForwarder(tt.listen, tt.socket, newLogger(io.Discard)); !errors.Is(err, errForwarder) {
			t.Errorf("%s: newForwarder = %v, want errForwarder", name, err)
		}

		argv := []string{launcher.Binary, forwardModeName, "--listen", tt.listen, "--socket", tt.socket}
		if code := launchForward(argv, newLogger(io.Discard)); code != launcher.ExitUsage {
			t.Errorf("%s: launchForward = %d, want %d", name, code, launcher.ExitUsage)
		}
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

		f, ferr := newForwarder(tt.listen, tt.socket, newLogger(out))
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

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(io.Discard))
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

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)

	go func() { served <- f.serve(ctx, ln) }()

	t.Cleanup(func() {
		cancel()

		if serr := <-served; serr != nil {
			t.Errorf("serve = %v, want nil", serr)
		}
	})

	return ln.Addr().String()
}

// readEcho reads one byte of c and waits at most wait for it.
func readEcho(c net.Conn, wait time.Duration) error {
	if err := c.SetReadDeadline(time.Now().Add(wait)); err != nil {
		return fmt.Errorf("set the deadline: %w", err)
	}

	if _, err := io.ReadFull(c, make([]byte, 1)); err != nil {
		return fmt.Errorf("read the echo: %w", err)
	}

	return nil
}

// TestForwardModeLimitsConnections checks that a connection over the limit
// waits, and goes on when another connection ends.
//
// Guard under test: the slots in serve. Without them, the last connection gets
// its answer at once.
func TestForwardModeLimitsConnections(t *testing.T) {
	t.Parallel()

	socket := serveSocket(t, func(c net.Conn) {
		if _, err := io.Copy(c, c); err != nil {
			t.Logf("the echo ended: %v", err)
		}
	})

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(io.Discard))
	if err != nil {
		t.Fatal(err)
	}

	f.maxConns = 2

	addr := serveForwarder(t, f)
	conns := make([]*net.TCPConn, 0, f.maxConns+1)

	for range f.maxConns + 1 {
		c := dialForwarder(t, addr)
		if _, err = io.WriteString(c, "x"); err != nil {
			t.Fatalf("write: %v", err)
		}

		conns = append(conns, c)
	}

	for i, c := range conns[:f.maxConns] {
		if err = readEcho(c, 20*time.Second); err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
	}

	last := conns[f.maxConns]
	if err = readEcho(last, 300*time.Millisecond); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("the connection over the limit = %v, want it to wait", err)
	}

	closeForTest(t, conns[0])

	if err = readEcho(last, 20*time.Second); err != nil {
		t.Errorf("the connection after a free slot: %v", err)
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
// still gets an answer that the job proxy sends a moment later.
//
// Guard under test: the drain time in carry. Without it, the answer is lost.
func TestForwardModeDrainsTheAnswer(t *testing.T) {
	t.Parallel()

	const answer = "HTTP/1.1 407 Proxy Authentication Required"

	socket := serveSocket(t, func(c net.Conn) {
		<-time.After(200 * time.Millisecond)

		if _, err := io.WriteString(c, answer); err != nil {
			t.Errorf("answer: %v", err)
		}
	})

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(io.Discard))
	if err != nil {
		t.Fatal(err)
	}

	step, inner := net.Pipe()
	defer closeForTest(t, step)

	go f.carry(t.Context(), brokenRead{inner})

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

	f, err := newForwarder("127.0.0.1:0", socket, newLogger(io.Discard))
	if err != nil {
		t.Fatal(err)
	}

	f.drain = 50 * time.Millisecond

	step, inner := net.Pipe()
	defer closeForTest(t, step)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	ended := make(chan struct{})

	go func() {
		f.carry(ctx, brokenWrite{inner})
		close(ended)
	}()

	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Error("the connection is still open")
		cancel()
		<-ended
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

	go func() { code <- proxyModeWith(opts, strings.NewReader(doc), out, newLogger(out), stop) }()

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
