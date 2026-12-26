package proxy

import (
	"io"
	"net"
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// stateConn sends each of its states.
type stateConn struct {
	net.Conn

	states chan http.ConnState
}

func (c *stateConn) ServerState(s http.ConnState) { c.states <- s }

// oneConn is a listener with one connection.
type oneConn struct {
	conns  chan net.Conn
	closed chan struct{}
}

func (l oneConn) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l oneConn) Close() error {
	close(l.closed)

	return nil
}

func (l oneConn) Addr() net.Addr { return &net.UnixAddr{Name: "test", Net: "unix"} }

// TestServeTellsTheState checks that a connection under the idle limit gets each state of
// the server.
//
// Guards under test: ConnState in newServer, the two calls of tellRequest in untilClose (the
// active state and the first of the two idle states), and the connection under idleConn in
// tellState.
func TestServeTellsTheState(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		e := newQueueEnv(t, 1, nil)
		srv := recordProxy(e.q).newServer(http.HandlerFunc(
			func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
		))

		server, client := net.Pipe()
		sc := &stateConn{Conn: server, states: make(chan http.ConnState, 10)}
		l := oneConn{conns: make(chan net.Conn, 1), closed: make(chan struct{})}
		l.conns <- sc

		served := make(chan error, 1)

		go func() { served <- srv.Serve(idleListener{Listener: l, idle: time.Hour}) }()
		go func() {
			if _, err := io.Copy(io.Discard, client); err != nil {
				t.Logf("the read of the client ended: %v", err)
			}
		}()

		if _, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: a.example.com\r\n\r\n"); err != nil {
			t.Fatal(err)
		}

		synctest.Wait()

		if err := srv.Close(); err != nil {
			t.Errorf("Close = %v", err)
		}

		if err := e.q.close(); err != nil {
			t.Errorf("close of the records = %v", err)
		}

		<-served
		synctest.Wait()
		close(sc.states)

		var got []http.ConnState
		for s := range sc.states {
			got = append(got, s)
		}

		if want := []http.ConnState{
			http.StateNew, http.StateActive, http.StateIdle, http.StateIdle, http.StateClosed,
		}; !slices.Equal(got, want) {
			t.Errorf("states = %v, want %v", got, want)
		}
	})
}
