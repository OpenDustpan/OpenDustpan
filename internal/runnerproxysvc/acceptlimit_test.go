package runnerproxysvc_test

import (
	"encoding/base64"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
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
}

func newPipeListener(conns int64, fail error) *pipeListener {
	l := &pipeListener{
		open: atomic.Int64{}, peak: atomic.Int64{}, fail: fail, left: atomic.Int64{}, closed: make(chan struct{}),
		second: make(chan struct{}), calls: atomic.Int64{}, clients: nil,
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

	return &countedConn{Conn: server, client: client, open: &l.open, once: sync.Once{}}, nil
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
}

func (c *countedConn) Close() error {
	c.once.Do(func() { c.open.Add(-1) })

	return errors.Join(c.Conn.Close(), c.client.Close())
}

// TestSessionListenerLimitsConnections checks that the job proxy never holds
// more open connections than the limit, also when none sends a request, and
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

	if got := inner.peak.Load(); got > limit {
		t.Errorf("open connections = %d, want at most %d", got, limit)
	}

	closeQuiet(l)
}

// TestSessionListenerCloseEndsTheWait checks that Close ends an Accept that
// waits because the limit is reached.
func TestSessionListenerCloseEndsTheWait(t *testing.T) {
	t.Parallel()

	l := runnerproxysvc.NewSessionListenerForTest(newPipeListener(2, nil), 1)

	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}

	defer closeQuiet(c)

	ended := make(chan error, 1)

	go func() {
		_, aerr := l.Accept()
		ended <- aerr
	}()

	closeQuiet(l)

	if err = <-ended; !errors.Is(err, net.ErrClosed) {
		t.Errorf("Accept after the close = %v, want net.ErrClosed", err)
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
		Assignment: assignment(inspectRule(testHost, 443)), Upstream: nil, Log: newLogBuf(), Resolver: nil,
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
// Guard under test: maxSessionConns in Serve. With a higher limit, connection
// 513 opens while 512 are open.
func TestServeLimitsConnections(t *testing.T) {
	t.Parallel()

	const limit = 512

	if got := runnerproxysvc.MaxSessionConnsForTest; got != limit {
		t.Fatalf("limit = %d, want %d", got, limit)
	}

	srv, err := runnerproxysvc.New(&runnerproxysvc.Config{
		TLS:        tlspolicy.Policy{},
		Assignment: assignment(inspectRule(testHost, 443)), Upstream: nil, Log: newLogBuf(), Resolver: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	inner := newPipeListener(limit+1, nil)
	inner.clients = make(chan net.Conn, limit+1)
	served := make(chan error, 1)

	go func() { served <- srv.Serve(inner, testCredential) }()

	first := <-inner.clients
	for range limit - 1 {
		<-inner.clients
	}

	// The end of one connection lets the last one in.
	closeQuiet(first)
	<-inner.clients

	if got := inner.peak.Load(); got != limit {
		t.Errorf("open connections = %d, want %d", got, limit)
	}

	if err = errors.Join(srv.Close(), <-served); err != nil {
		t.Errorf("the end of the job proxy = %v", err)
	}
}

// TestSessionConnIdleLimitFreesTheSlot checks that a connection with a valid
// credential that sends no more bytes closes, so it cannot hold its slot.
//
// Guard under test: watch in sessionConn. Without it, the second read waits
// until the time limit of the test.
func TestSessionConnIdleLimitFreesTheSlot(t *testing.T) {
	t.Parallel()

	inner := newPipeListener(1, nil)
	inner.clients = make(chan net.Conn, 1)
	l := runnerproxysvc.NewIdleListenerForTest(inner, testCredential, 200*time.Millisecond)

	defer closeQuiet(l)

	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}

	defer closeQuiet(c)

	head := "POST http://" + testHost + "/ HTTP/1.1\r\nHost: " + testHost + "\r\nContent-Length: 1000\r\n" +
		"Proxy-Authorization: " + basicAuth(testCredential) + "\r\n\r\n"
	client := <-inner.clients

	go func() {
		if _, werr := io.WriteString(client, head); werr != nil {
			t.Errorf("send the head: %v", werr)
		}
	}()

	got := make([]byte, len(head))
	if _, err = io.ReadFull(c, got); err != nil || string(got) != head {
		t.Fatalf("read of the head = %q, %v", got, err)
	}

	if _, err = c.Read(got); err == nil {
		t.Error("a read of a silent connection gave a byte, want an error")
	}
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
