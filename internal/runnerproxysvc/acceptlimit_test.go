package runnerproxysvc_test

import (
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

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
}

func newPipeListener(conns int64, fail error) *pipeListener {
	l := &pipeListener{
		open: atomic.Int64{}, peak: atomic.Int64{}, fail: fail, left: atomic.Int64{}, closed: make(chan struct{}),
		second: make(chan struct{}), calls: atomic.Int64{},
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

// TestSessionConnectionLimit checks the limit that Serve uses: more than the
// 256 tunnels and TLS ends of the core, and a small part of the file
// descriptors of a runner.
func TestSessionConnectionLimit(t *testing.T) {
	t.Parallel()

	if got := runnerproxysvc.MaxSessionConnsForTest; got != 512 {
		t.Errorf("limit = %d, want 512", got)
	}
}
