package runnerproxysvc_test

import (
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/runnerproxysvc"
	"opendustpan.org/opendustpan/pkg/launcher/proxy"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// TestSilentConnectionsDoNotHoldTheProxy checks that a step that opens each connection
// that the job proxy takes, and sends nothing, does not stop the calls of the launcher:
// the next connection gets its answer with no wait.
//
// Guard under test: the eviction in the Accept of sessionListener.
func TestSilentConnectionsDoNotHoldTheProxy(t *testing.T) {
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

		conns := runnerproxysvc.MaxSessionConnsForTest + 1
		inner := newPipeListener(int64(conns), nil)
		inner.clients = make(chan net.Conn, conns)
		served := make(chan error, 1)

		go func() { served <- srv.Serve(inner, testCredential) }()

		synctest.Wait()

		if got := len(inner.clients); got != conns {
			t.Errorf("the job proxy took %d connections with no wait, want %d", got, conns)
		}

		if got := inner.peak.Load(); got > int64(runnerproxysvc.MaxSessionConnsForTest) {
			t.Errorf("open connections = %d, want at most %d", got, runnerproxysvc.MaxSessionConnsForTest)
		}

		// The step opened the first connection, so it is the one that ends.
		if _, err = (<-inner.clients).Read(
			make([]byte, 1),
		); !errors.Is(err, io.EOF) &&
			!errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("read of the oldest connection = %v, want its end", err)
		}

		if err = errors.Join(srv.Close(), <-served); err != nil {
			t.Errorf("the end of the job proxy = %v", err)
		}
	})
}

// stateConn returns the next connection of l, whose state a test sets.
func stateConn(t *testing.T, l net.Listener) proxy.StateConn {
	t.Helper()

	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}

	sc, ok := c.(proxy.StateConn)
	if !ok {
		t.Fatalf("the connection %T does not take its state", c)
	}

	return sc
}

// TestABusyConnectionStaysOpen checks which connection the job proxy closes at the limit:
// never one with a request or a tunnel, and first the one that has no request for the
// longest time.
//
// Guards under test: the remove for a request and for a tunnel, and the add for the end
// of a request, in ServerState.
func TestABusyConnectionStaysOpen(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const limit = 3

		inner := newPipeListener(limit+1, nil)
		inner.clients = make(chan net.Conn, limit+1)
		l := runnerproxysvc.NewSessionListenerForTest(inner, limit)

		request, tunnel, done := stateConn(t, l), stateConn(t, l), stateConn(t, l)
		request.ServerState(http.StateActive)
		tunnel.ServerState(http.StateActive)
		tunnel.ServerState(http.StateHijacked)
		done.ServerState(http.StateActive)

		next := make(chan net.Conn, 1)

		go func() {
			c, err := l.Accept()
			if err != nil {
				t.Errorf("Accept = %v", err)
			}

			next <- c
		}()

		synctest.Wait()

		if len(next) != 0 || inner.open.Load() != limit {
			t.Fatalf("%d open connections, want %d busy ones and an Accept that waits", inner.open.Load(), limit)
		}

		// The request ends, so its connection has the state idle and is the one to close.
		done.ServerState(http.StateIdle)
		synctest.Wait()

		if got := inner.open.Load(); got != limit-1 {
			t.Errorf("%d open connections after the end of a request, want %d", got, limit-1)
		}

		for name, c := range map[string]net.Conn{"request": request, "tunnel": tunnel} {
			if err := c.SetDeadline(time.Time{}); err != nil {
				t.Errorf("the connection with a %s closed: %v", name, err)
			}
		}

		closeQuiet(done)
		synctest.Wait()

		if len(next) != 1 {
			t.Fatal("the next connection still waits after the close of an idle one")
		}

		for _, c := range []io.Closer{request, tunnel, <-next, l} {
			closeQuiet(c)
		}
	})
}
