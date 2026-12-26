package proxy

import (
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// stateConn sends the name of each method that tells its state.
type stateConn struct {
	net.Conn

	states chan string
}

func (c *stateConn) RequestBegan()    { c.states <- "began" }
func (c *stateConn) RequestAnswered() { c.states <- "answered" }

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

// serveOneState serves one connection that sends request, and returns the states that the
// connection got.
func serveOneState(t *testing.T, request string) []string {
	t.Helper()

	e := newQueueEnv(t, 1, nil)
	srv := recordProxy(e.q).newServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
	))

	server, client := net.Pipe()
	sc := &stateConn{Conn: server, states: make(chan string, 10)}
	l := oneConn{conns: make(chan net.Conn, 1), closed: make(chan struct{})}
	l.conns <- sc

	served := make(chan error, 1)

	go func() { served <- srv.Serve(idleListener{Listener: l, idle: time.Hour}) }()
	go func() {
		if _, err := io.Copy(io.Discard, client); err != nil {
			t.Logf("the read of the client ended: %v", err)
		}
	}()

	if _, err := io.WriteString(client, request); err != nil {
		t.Fatal(err)
	}

	synctest.Wait()

	if err := errors.Join(srv.Close(), e.q.close()); err != nil {
		t.Errorf("the end of the server = %v", err)
	}

	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("Serve = %v, want http.ErrServerClosed", err)
	}

	synctest.Wait()
	close(sc.states)

	return slices.Collect(func(yield func(string) bool) {
		for s := range sc.states {
			if !yield(s) {
				return
			}
		}
	})
}

// TestServeTellsTheState checks that a connection under the idle limit gets the begin and
// the answer of a request, and none of them for a request that the HTTP server refuses
// itself.
//
// Guards under test: the two calls of tellConn in untilClose, and the connection under
// idleConn in tellConn.
func TestServeTellsTheState(t *testing.T) {
	t.Parallel()

	const head = "GET / HTTP/1.1\r\nHost: a.example.com\r\n"

	for name, tt := range map[string]struct {
		request string
		want    []string
	}{
		"a request":                    {head + "\r\n", []string{"began", "answered"}},
		"a refusal of the HTTP server": {head + "Expect: x\r\n\r\n", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				if got := serveOneState(t, tt.request); !slices.Equal(got, tt.want) {
					t.Errorf("states = %v, want %v", got, tt.want)
				}
			})
		})
	}
}
