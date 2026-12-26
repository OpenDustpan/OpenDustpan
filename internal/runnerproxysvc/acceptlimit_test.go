package runnerproxysvc_test

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// pipeListener answers each Accept with a new connection in memory. It counts
// the open connections and keeps the highest count.
type pipeListener struct {
	open, peak atomic.Int64
	// fail is the error of the first Accept, or nil.
	fail error
	// closed ends an Accept after the connections in left.
	left   atomic.Int64
	closed chan struct{}
	// second closes when Accept runs for the second time.
	second chan struct{}
	calls  atomic.Int64
	// clients gets the client side of each connection, when it is not nil.
	clients chan net.Conn
	// last is the connection of the last Accept. Read it after that Accept.
	last *countedConn
}

func newPipeListener(conns int64, fail error) *pipeListener {
	l := &pipeListener{
		open: atomic.Int64{}, peak: atomic.Int64{}, fail: fail, left: atomic.Int64{}, closed: make(chan struct{}),
		second: make(chan struct{}), calls: atomic.Int64{}, clients: nil, last: nil,
	}
	l.left.Store(conns)

	return l
}

func (l *pipeListener) Accept() (net.Conn, error) {
	if l.calls.Add(1) == 2 {
		close(l.second)
	}

	if err := l.fail; err != nil {
		l.fail = nil

		return nil, err
	}

	if l.left.Add(-1) < 0 {
		<-l.closed

		return nil, net.ErrClosed
	}

	l.peak.Store(max(l.peak.Load(), l.open.Add(1)))

	server, client := net.Pipe()
	if l.clients != nil {
		l.clients <- client
	}

	c := &countedConn{Conn: server, client: client, open: &l.open, once: sync.Once{}, closes: atomic.Int64{}}
	l.last = c

	return c, nil
}

func (l *pipeListener) Close() error {
	close(l.closed)

	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "test", Net: "unix"} }

// countedConn counts its close.
type countedConn struct {
	net.Conn

	client net.Conn
	open   *atomic.Int64
	once   sync.Once
	closes atomic.Int64
}

func (c *countedConn) Close() error {
	c.closes.Add(1)
	c.once.Do(func() { c.open.Add(-1) })

	return errors.Join(c.Conn.Close(), c.client.Close())
}

// TestSessionListenerLimitsConnections checks that the job proxy never holds
// more open connections than the limit and one that waits, also when none sends a request, and
// that a close, also a second one, frees one place.
//
// Guard under test: the slots of sessionListener. Without them, the peak is
// the number of all connections.
func TestSessionListenerLimitsConnections(t *testing.T) {
	t.Parallel()

	const limit, conns = 3, 10

	inner := newPipeListener(conns, nil)
	l := runnerproxysvc.NewSessionListenerForTest(inner, limit)
	accepted := make(chan net.Conn, conns)

	go func() {
		defer close(accepted)

		for range conns {
			c, err := l.Accept()
			if err != nil {
				t.Errorf("Accept: %v", err)

				return
			}

			accepted <- c
		}
	}()

	for c := range accepted {
		closeQuiet(c)
		closeQuiet(c)
	}

	// One more connection can wait for its place.
	if got := inner.peak.Load(); got > limit+1 {
		t.Errorf("open connections = %d, want at most %d and one that waits", got, limit)
	}

	closeQuiet(l)
}

// TestSessionListenerCloseEndsTheWait checks that Close ends an Accept that
// waits because the limit is reached.
func TestSessionListenerCloseEndsTheWait(t *testing.T) {
	t.Parallel()

	l := runnerproxysvc.NewSessionListenerForTest(newPipeListener(2, nil), 1)

	// The connection has a request, so the job proxy does not close it.
	c := stateConn(t, l)
	c.ServerState(http.StateActive)

	defer closeQuiet(c)

	ended := make(chan error, 1)

	go func() {
		_, aerr := l.Accept()
		ended <- aerr
	}()

	closeQuiet(l)

	if err := <-ended; !errors.Is(err, net.ErrClosed) {
		t.Errorf("Accept after the close = %v, want net.ErrClosed", err)
	}
}

// TestSessionListenerTakesNoneAfterTheClose checks that a closed listener gives no
// connection, also when one still comes and a slot is free.
//
// Guard under test: the first check of closing in slot.
func TestSessionListenerTakesNoneAfterTheClose(t *testing.T) {
	t.Parallel()

	inner := newPipeListener(1, nil)
	l := runnerproxysvc.NewSessionListenerForTest(inner, 1)
	closeQuiet(l)

	if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Accept after the close = %v, want net.ErrClosed", err)
	}

	if got := inner.open.Load(); got != 0 {
		t.Errorf("%d connections are open after the close, want 0", got)
	}
}

// TestServeGoesOnAfterATemporaryAcceptError checks that a job proxy goes on
// when one accept fails because no file descriptor is free. The end of the job
// proxy ends the job.
//
// Guard under test: keepErr in Accept. When Accept wraps the error, Serve ends
// with it before the next connection.
func TestServeGoesOnAfterATemporaryAcceptError(t *testing.T) {
	t.Parallel()

	srv, err := runnerproxysvc.New(&runnerproxysvc.Config{
		TLS:        tlspolicy.Policy{},
		Assignment: assignment(inspectRule(testHost, 443)), Upstream: nil, Records: newSender(), Log: newLogBuf(),
		Resolver: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	inner := newPipeListener(1, &net.OpError{
		Op: "accept", Net: "unix", Source: nil, Addr: nil, Err: syscall.EMFILE,
	})
	served := make(chan error, 1)

	go func() { served <- srv.Serve(inner, testCredential) }()

	select {
	case <-inner.second:
	case err = <-served:
		t.Fatalf("Serve ended with %v after a temporary error", err)
	}

	if err = srv.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}

	if err = <-served; err != nil {
		t.Errorf("Serve = %v after the close, want nil", err)
	}
}

// TestSessionListenerFailedAcceptKeepsNoSlot checks that an accept that failed
// gives its slot back: with one slot, the next accept must not wait.
func TestSessionListenerFailedAcceptKeepsNoSlot(t *testing.T) {
	t.Parallel()

	l := runnerproxysvc.NewSessionListenerForTest(newPipeListener(1, syscall.EMFILE), 1)
	defer closeQuiet(l)

	if _, err := l.Accept(); !errors.Is(err, syscall.EMFILE) {
		t.Fatalf("first Accept = %v, want EMFILE", err)
	}

	// A lost slot holds the test until its time limit.
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}

	closeQuiet(c)
}

// TestServeLimitsConnections checks the limit that Serve uses: more than the
// 256 tunnels and TLS ends of the core.
//
// Guard under test: maxSessionConns in Serve. With a higher limit, 513
// connections stay open.
func TestServeLimitsConnections(t *testing.T) {
	t.Parallel()

	const limit = 512

	if got := runnerproxysvc.MaxSessionConnsForTest; got != limit {
		t.Fatalf("limit = %d, want %d", got, limit)
	}

	synctest.Test(t, func(t *testing.T) {
		srv, err := runnerproxysvc.New(&runnerproxysvc.Config{
			TLS:        tlspolicy.Policy{},
			Assignment: assignment(inspectRule(testHost, 443)), Upstream: nil, Records: newSender(), Log: newLogBuf(),
			Resolver: nil,
		})
		if err != nil {
			t.Fatal(err)
		}

		inner := newPipeListener(limit+1, nil)
		inner.clients = make(chan net.Conn, limit+1)
		served := make(chan error, 1)

		go func() { served <- srv.Serve(inner, testCredential) }()

		for range limit + 1 {
			<-inner.clients
		}

		synctest.Wait()

		// The last one takes the place of another one.
		if got := inner.open.Load(); got != limit {
			t.Errorf("open connections = %d, want %d", got, limit)
		}

		if err = errors.Join(srv.Close(), <-served); err != nil {
			t.Errorf("the end of the job proxy = %v", err)
		}
	})
}

// fakeWait waits for d on the fake clock of a synctest bubble.
func fakeWait(t *testing.T, d time.Duration) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()

	<-ctx.Done()
}

// silentPost is the head of a plain request whose body never comes.
func silentPost() string {
	return "POST http://" + testHost + "/ HTTP/1.1\r\nHost: " + testHost + "\r\nContent-Length: 1000\r\n" +
		"Proxy-Authorization: " + basicAuth(testCredential) + "\r\n\r\n"
}

// idleConns returns the step side and the proxy side of one connection with the
// idle limit idle. The proxy side read the head of a valid request.
func idleConns(t *testing.T, idle time.Duration) (*countedConn, net.Conn) {
	t.Helper()

	inner := newPipeListener(1, nil)

	c, err := runnerproxysvc.NewIdleListenerForTest(inner, testCredential, idle).Accept()
	if err != nil {
		t.Fatal(err)
	}

	head := silentPost()

	go func() {
		if _, werr := io.WriteString(inner.last.client, head); werr != nil {
			t.Errorf("send the head: %v", werr)
		}
	}()

	got := make([]byte, len(head))
	if _, err = io.ReadFull(c, got); err != nil || string(got) != head {
		t.Fatalf("read of the head = %q, %v", got, err)
	}

	return inner.last, c
}

// TestSessionConnIdleLimit checks that a connection ends after the idle limit,
// and that a byte in one direction alone starts the limit again.
//
// Guards under test: watch and moved in sessionConn.
func TestSessionConnIdleLimit(t *testing.T) {
	t.Parallel()

	const idle = time.Minute

	for _, upload := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			step, proxy := idleConns(t, idle)

			from, to := proxy, step.client
			if upload {
				from, to = step.client, proxy
			}

			for range 5 {
				fakeWait(t, idle*3/4)
				moveByte(t, from, to)
			}

			fakeWait(t, 2*idle)

			if _, err := proxy.Read(make([]byte, 1)); err == nil {
				t.Errorf("upload %v: the connection is open after the idle limit", upload)
			}

			closeQuiet(proxy)
		})
	}
}

// moveByte sends one byte over the pipe between from and to.
func moveByte(t *testing.T, from, to net.Conn) {
	t.Helper()

	sent := make(chan error, 1)

	go func() {
		_, err := from.Write([]byte("x"))
		sent <- err
	}()

	_, err := to.Read(make([]byte, 1))
	if err = errors.Join(err, <-sent); err != nil {
		t.Fatalf("a byte within the idle limit: %v", err)
	}
}

// TestSessionConnCloseStopsTheLimit checks that a closed connection keeps no
// timer, which would hold its memory until the idle limit.
func TestSessionConnCloseStopsTheLimit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		step, proxy := idleConns(t, time.Minute)
		closeQuiet(proxy)
		fakeWait(t, time.Hour)

		if got := step.closes.Load(); got != 1 {
			t.Errorf("the connection closed %d times, want 1", got)
		}
	})
}

// TestServeEndsSilentConnections checks the idle limit that Serve uses. A step
// with a valid credential that sends no body must not hold its slot.
func TestServeEndsSilentConnections(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		srv, err := runnerproxysvc.New(&runnerproxysvc.Config{
			TLS:        tlspolicy.Policy{},
			Assignment: assignment(inspectRule(testHost, 443)), Upstream: nil, Records: newSender(), Log: newLogBuf(),
			Resolver: nil,
		})
		if err != nil {
			t.Fatal(err)
		}

		inner := newPipeListener(1, nil)
		inner.clients = make(chan net.Conn, 1)
		served := make(chan error, 1)

		go func() { served <- srv.Serve(inner, testCredential) }()

		client := <-inner.clients
		if _, err = io.WriteString(client, silentPost()); err != nil {
			t.Fatal(err)
		}

		go func() {
			if _, cerr := io.Copy(io.Discard, client); cerr != nil {
				t.Logf("the read of the step ended: %v", cerr)
			}
		}()

		fakeWait(t, 3*time.Minute)

		if got := inner.open.Load(); got != 0 {
			t.Errorf("%d connections are open after 3 minutes with no byte, want 0", got)
		}

		if err = errors.Join(srv.Close(), <-served); err != nil {
			t.Errorf("the end of the job proxy = %v", err)
		}
	})
}

// TestSessionConnCloseWriteKeepsTheReadSide checks that the end of the write
// side leaves the read side of a step open.
func TestSessionConnCloseWriteKeepsTheReadSide(t *testing.T) {
	t.Parallel()

	var lc net.ListenConfig

	tcp, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	l := runnerproxysvc.NewIdleListenerForTest(tcp, testCredential, time.Hour)
	defer closeQuiet(l)

	var d net.Dialer

	client, err := d.DialContext(t.Context(), "tcp", tcp.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	defer closeQuiet(client)

	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}

	defer closeQuiet(c)

	hc, ok := c.(interface{ CloseWrite() error })
	if !ok {
		t.Fatalf("a %T cannot end its write side", c)
	}

	if err = hc.CloseWrite(); err != nil {
		t.Fatal(err)
	}

	head := "CONNECT " + testHost + ":443 HTTP/1.1\r\nProxy-Authorization: " + basicAuth(testCredential) + "\r\n\r\n"
	if _, err = io.WriteString(client, head); err != nil {
		t.Fatal(err)
	}

	got := make([]byte, len(head))
	if _, err = io.ReadFull(c, got); err != nil || string(got) != head {
		t.Errorf("read after the end of the write side = %q, %v", got, err)
	}
}

// basicAuth returns the header value of the session credential.
func basicAuth(credential string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(runnerproxysvc.SessionUser+":"+credential))
}
