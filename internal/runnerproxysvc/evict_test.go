package runnerproxysvc_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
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

		if got := inner.peak.Load(); got > int64(conns) {
			t.Errorf("open connections = %d, want at most %d", got, conns)
		}

		// The step opened the first connection, so it is the one that ends.
		_, err = (<-inner.clients).Read(make([]byte, 1))
		if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("read of the oldest connection = %v, want its end", err)
		}

		if err = errors.Join(srv.Close(), <-served); err != nil {
			t.Errorf("the end of the job proxy = %v", err)
		}
	})
}

// heldConn is a connection of the listener, whose state a test sets.
type heldConn struct{ proxy.StateConn }

// nextConn returns the next connection of l.
func nextConn(t *testing.T, l net.Listener) heldConn {
	t.Helper()

	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}

	sc, ok := c.(proxy.StateConn)
	if !ok {
		t.Fatalf("the connection %T does not take its state", c)
	}

	return heldConn{sc}
}

// acceptLater accepts the next connection of l, which can wait.
func acceptLater(t *testing.T, l net.Listener) <-chan net.Conn {
	t.Helper()

	next := make(chan net.Conn, 1)

	go func() {
		c, err := l.Accept()
		if err != nil {
			t.Errorf("Accept = %v", err)
		}

		next <- c
	}()

	synctest.Wait()

	return next
}

// endBusy closes the connections in busy, and fails for one that is closed already.
func endBusy(t *testing.T, busy []heldConn) {
	t.Helper()

	for i, c := range busy {
		if err := c.SetDeadline(time.Time{}); err != nil {
			t.Errorf("the busy connection %d closed: %v", i, err)
		}

		closeQuiet(c)
	}
}

// TestABusyConnectionStaysOpen checks which connection the job proxy closes at the limit:
// never one with a request, and first the one that has no request for the longest time.
//
// Guards under test: the remove in RequestBegan and the add in RequestAnswered.
func TestABusyConnectionStaysOpen(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const limit = 3

		inner := newPipeListener(limit+1, nil)
		inner.clients = make(chan net.Conn, limit+1)
		l := runnerproxysvc.NewSessionListenerForTest(inner, limit)

		busy := []heldConn{nextConn(t, l), nextConn(t, l)}
		done := nextConn(t, l)

		for _, c := range append(busy, done) {
			c.RequestBegan()
		}

		next := acceptLater(t, l)
		if len(next) != 0 || inner.open.Load() != limit+1 {
			t.Fatalf("%d open connections, want %d busy ones and one that waits", inner.open.Load(), limit)
		}

		// The request ends, so its connection is the one to close.
		done.RequestAnswered()
		synctest.Wait()

		if got := inner.open.Load(); len(next) != 1 || got != limit {
			t.Fatalf("%d open connections after the end of a request, want %d with the new one", got, limit)
		}

		// An answer that comes after the close does not add the connection again.
		done.RequestAnswered()

		if runnerproxysvc.QuietForTest(l) != 1 {
			t.Error("the closed connection is there again, want only the new one")
		}

		endBusy(t, busy)

		for _, c := range []io.Closer{done, <-next, l} {
			closeQuiet(c)
		}

		if got := runnerproxysvc.QuietForTest(l); got != 0 {
			t.Errorf("%d connections are there after their close, want 0", got)
		}
	})
}

// chanListener gives the connections of a test.
type chanListener struct {
	conns  chan net.Conn
	closed chan struct{}
	// open counts the connections that the job proxy did not close.
	open *atomic.Int64
}

func (l chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l chanListener) Close() error {
	close(l.closed)

	return nil
}

func (chanListener) Addr() net.Addr { return &net.UnixAddr{Name: "test", Net: "unix"} }

// request opens a connection, sends head and returns the client side with the status of the
// answer, or 0 when the job proxy closed the connection.
func (l chanListener) request(t *testing.T, head string) (net.Conn, int) {
	t.Helper()

	server, client := net.Pipe()
	l.open.Add(1)
	l.conns <- &countedConn{Conn: server, client: client, open: l.open, once: sync.Once{}, closes: atomic.Int64{}}
	// The job proxy has the connection before its request comes.
	synctest.Wait()

	if _, err := io.WriteString(client, head); err != nil {
		return client, 0
	}

	line, err := bufio.NewReader(client).ReadString('\n')
	if err != nil {
		return client, 0
	}

	var status int
	if _, err = fmt.Sscanf(line, "HTTP/1.1 %d", &status); err != nil {
		t.Errorf("the answer begins with %q: %v", line, err)
	}

	return client, status
}

// TestRefusedBodiesDoNotHoldTheProxy checks that a step that sends many requests that get a
// refusal, and never sends their bodies, does not stop the next connection. The server waits
// for each of these bodies.
//
// Guards under test: tellConn in the core of the job proxy, and the order
// in Accept: with the close before the connection, the job proxy closes the newest connection.
func TestRefusedBodiesDoNotHoldTheProxy(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		header string
		want   int
	}{
		"no rule allows them": {"", http.StatusForbidden},
		// The HTTP server refuses these itself, and the job proxy never sees them.
		"an unknown Expect header": {"Expect: x\r\n", http.StatusExpectationFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			holdsRefusedBodies(t, tt.header, tt.want)
		})
	}
}

// sendRefused sends n requests, each one on its own connection, that get the status want. It
// returns the connections, which stay open on the side of the step.
func sendRefused(t *testing.T, l chanListener, n int, request string, want int) []net.Conn {
	t.Helper()

	held := make([]net.Conn, 0, n)

	for i := range n {
		c, status := l.request(t, request)
		held = append(held, c)

		if status != want {
			t.Errorf("connection %d = %d, want %d", i, status, want)

			break
		}
	}

	return held
}

// holdsRefusedBodies fills the job proxy with requests that have header and that get the
// status want, and then sends a call that a rule allows.
func holdsRefusedBodies(t *testing.T, header string, want int) {
	t.Helper()

	synctest.Test(t, func(t *testing.T) {
		srv, err := runnerproxysvc.New(&runnerproxysvc.Config{
			TLS:        tlspolicy.Policy{},
			Assignment: assignment(inspectRule(testHost, 443)), Upstream: nil, Records: newSender(), Log: newLogBuf(),
			Resolver: nil,
		})
		if err != nil {
			t.Fatal(err)
		}

		l := chanListener{conns: make(chan net.Conn), closed: make(chan struct{}), open: new(atomic.Int64)}
		served := make(chan error, 1)

		go func() { served <- srv.Serve(l, testCredential) }()

		// The idle limits must not free the connections: no time passes on the fake clock.
		soon, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()

		body := "POST http://denied.example/x HTTP/1.1\r\nHost: denied.example\r\n" + basicOf(testCredential) +
			header + "Content-Length: 200000\r\n\r\n"

		held := sendRefused(t, l, runnerproxysvc.MaxSessionConnsForTest+2, body, want)
		defer func() {
			for _, c := range held {
				closeQuiet(c)
			}
		}()

		if got := int(l.open.Load()); got != runnerproxysvc.MaxSessionConnsForTest {
			t.Errorf("the step holds %d connections, want each of the %d", got, runnerproxysvc.MaxSessionConnsForTest)
		}

		c, status := l.request(t, "CONNECT "+testHost+":443 HTTP/1.1\r\nHost: "+testHost+":443\r\n"+
			basicOf(testCredential)+"\r\n")
		defer closeQuiet(c)

		if status != http.StatusOK {
			t.Errorf("a call that a rule allows, after them = %d, want 200", status)
		}

		if soon.Err() != nil {
			t.Error("a connection waited, want each answer with no wait")
		}

		if err = errors.Join(srv.Close(), <-served); err != nil {
			t.Errorf("the end of the job proxy = %v", err)
		}

		// The server waits for a short time after an answer that ends a connection.
		<-time.NewTimer(time.Second).C
	})
}
