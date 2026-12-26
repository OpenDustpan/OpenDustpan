package proxy_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher/proxy"
)

const (
	// slowIdle is the idle limit of the slow transfers, and slowPause is the
	// time between two parts, below that limit.
	slowIdle  = 2 * time.Minute
	slowPause = 90 * time.Second
	// slowParts is the number of parts. The whole transfer takes much longer
	// than the idle limit.
	slowParts = 6
	// slowPart is the size of a part of a download. The scan for a credential
	// holds back the last bytes of a response, so a part is larger than those. Smaller parts can reach
	// the client too late: Limits.IdleTimeout names this limit.
	slowPart = 1024
)

// slowLimits are the limits of a slow transfer.
func slowLimits() proxy.Limits {
	l := noLimits()
	l.IdleTimeout = slowIdle

	return l
}

// slowParted writes the parts of a slow answer.
func slowParted(t *testing.T) http.HandlerFunc {
	t.Helper()

	return func(w http.ResponseWriter, _ *http.Request) {
		// The headers go out at once: the limit of the response headers is shorter
		// than a pause.
		for i := range slowParts + 1 {
			if i > 0 {
				pause(t, slowPause)
				write(w, strings.Repeat("x", slowPart))
			}

			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush: %v", err)
			}
		}
	}
}

// TestSlowTransfer checks that a download goes on for longer than the idle
// limit. The client sends no byte in that time. It runs on pipes in a synctest
// bubble, so the limits run on a fake clock.
//
// Guard under test: written in idleConn. Without it, the job proxy ends the
// connection after the idle limit.
func TestSlowTransfer(t *testing.T) {
	t.Parallel()

	want := strings.Repeat("x", slowParts*slowPart)

	for name, rules := range map[string]func(int) string{"tunnel": tunnelRules, "inspect": defaultRules} {
		synctest.Test(t, func(t *testing.T) {
			e := newPipeEnv(t, withRules(rules), withLimits(slowLimits()), withHandler(slowParted(t)))

			roots := e.caPool()
			if name == "tunnel" {
				roots = e.up.pool
			}

			c := dialUnbound(t, e, roots)
			send(t, c, "GET /v1/items HTTP/1.1\r\nHost: "+testHost+":"+portOf(e)+"\r\nConnection: close\r\n\r\n")

			resp, err := http.ReadResponse(newReader(c), nil)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}

			got, err := io.ReadAll(resp.Body)
			if err = errors.Join(err, resp.Body.Close()); err != nil || string(got) != want {
				t.Errorf("%s: the client got %d bytes, %v; want %d", name, len(got), err, len(want))
			}
		})
	}
}

// dialUnbound opens a TLS connection to the fake host through the proxy. The
// other helpers bound each connection to ioWait, and a slow transfer takes
// longer.
func dialUnbound(t *testing.T, e *env, roots *x509.CertPool) net.Conn {
	t.Helper()

	c, err := e.pipe.dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	return dialTLSOver(t, e, c, roots)
}

// dialTLSOver opens a TLS connection to the fake host over c, a connection to the
// proxy.
func dialTLSOver(t *testing.T, e *env, c net.Conn, roots *x509.CertPool) *tls.Conn {
	t.Helper()

	target := testHost + ":" + portOf(e)
	send(t, c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")

	br := newReader(c)

	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}

	if err = resp.Body.Close(); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT = %d, %v", resp.StatusCode, err)
	}

	tc := tls.Client(&bufferedConn{Conn: c, br: br}, &tls.Config{
		ServerName: testHost, RootCAs: roots, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
	})
	if err = tc.HandshakeContext(t.Context()); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if cerr := tc.Close(); cerr != nil {
			t.Logf("close: %v", cerr)
		}
	})

	return tc
}

// TestIdleConnKeepsTheOtherDirection checks that the writes keep a read open
// that gets no byte, and that the read ends after the last write.
func TestIdleConnKeepsTheOtherDirection(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := newIdleRead(t)

		go func() {
			if _, err := io.Copy(io.Discard, r.peer); err != nil {
				t.Errorf("the peer: %v", err)
			}
		}()

		for range slowParts {
			pause(t, slowPause)

			if _, err := r.conn.Write([]byte("x")); err != nil {
				t.Errorf("write: %v", err)
			}
		}

		synctest.Wait()

		select {
		case err := <-r.ended:
			t.Fatalf("the read ended with %v during the transfer", err)
		default:
		}

		if err := <-r.ended; !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("the read after the transfer = %v, want a timeout", err)
		}

		r.shut(t)
	})
}

// TestIdleConnKeepsTheDeadlineOfTheOwner checks that a deadline in the past
// ends a read that waits, and the next one. net/http ends a read this way.
//
// Guard under test: readEnd in idleConn. Without it, the read starts again.
func TestIdleConnKeepsTheDeadlineOfTheOwner(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		r := newIdleRead(t)

		synctest.Wait()

		if err := r.conn.SetReadDeadline(time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}

		synctest.Wait()

		select {
		case err := <-r.ended:
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("the read = %v, want a timeout", err)
			}
		default:
			t.Error("the read waits after its deadline")
		}

		go func() {
			_, err := r.conn.Read(make([]byte, 1))
			r.ended <- err
		}()

		synctest.Wait()

		select {
		case err := <-r.ended:
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("the next read = %v, want a timeout", err)
			}
		default:
			t.Error("the next read waits after the deadline")
		}

		r.shut(t)
	})
}

// idleRead is a connection with the idle limit, its peer, and the results of
// the reads that wait on the connection.
type idleRead struct {
	conn, peer net.Conn
	ended      chan error
}

func newIdleRead(t *testing.T) *idleRead {
	t.Helper()

	inner, peer := net.Pipe()
	r := &idleRead{conn: proxy.NewIdleConnForTest(inner, slowIdle), peer: peer, ended: make(chan error, 2)}

	go func() {
		_, err := r.conn.Read(make([]byte, 1))
		r.ended <- err
	}()

	return r
}

// shut closes both ends.
func (r *idleRead) shut(t *testing.T) {
	t.Helper()

	if err := errors.Join(r.conn.Close(), r.peer.Close()); err != nil {
		t.Errorf("close: %v", err)
	}
}

// deadHost makes the first connection of the fake host dead after its first
// answer: it takes each byte and sends none, as when a load balancer forgets the
// connection.
type deadHost struct {
	conns atomic.Int64
	dead  atomic.Bool
}

// wrap returns the connection of the host.
func (d *deadHost) wrap(c net.Conn) net.Conn {
	return &deadConn{Conn: c, host: d, first: d.conns.Add(1) == 1}
}

type deadConn struct {
	net.Conn

	host  *deadHost
	first bool
}

func (c *deadConn) Write(b []byte) (int, error) {
	if c.first && c.host.dead.Load() {
		return len(b), nil
	}

	n, err := c.Conn.Write(b)
	if err != nil {
		return n, fmt.Errorf("write: %w", err)
	}

	return n, nil
}

// TestDeadSharedConnection checks that the job proxy leaves a dead HTTP/2
// connection to a host while new requests keep coming.
//
// Guard under test: the pings of the transport. Without them, each new request
// keeps the dead connection open.
func TestDeadSharedConnection(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		host := &deadHost{conns: atomic.Int64{}, dead: atomic.Bool{}}
		limits := slowLimits()
		limits.ResponseHeaderTimeout = time.Minute

		var protos sync.Map

		e := newPipeEnv(t, withLimits(limits), func(o *options) { o.host = host.wrap },
			withHandler(func(w http.ResponseWriter, r *http.Request) {
				protos.Store(r.Proto, true)
				write(w, "ok")
			}))

		if got := unboundStatus(t, e); got != http.StatusOK {
			t.Fatalf("the first request = %d, want 200", got)
		}

		if _, ok := protos.Load("HTTP/2.0"); !ok {
			t.Fatal("the request to the host did not use HTTP/2")
		}

		host.dead.Store(true)

		var got []int

		for range slowParts {
			got = append(got, unboundStatus(t, e))
			if got[len(got)-1] == http.StatusOK {
				return
			}

			pause(t, 20*time.Second)
		}

		t.Errorf("the requests after the host died = %v, want a new connection and 200", got)
	})
}

// TestSlowUploadToASilentHost checks that an upload over HTTP/2 goes on for
// longer than the idle limit, also when the host sends nothing until the end.
//
// Guard under test: written in idleConn.
func TestSlowUploadToASilentHost(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		type upload struct {
			proto string
			size  int
			err   error
		}

		got := make(chan upload, 1)
		e := newPipeEnv(t, withLimits(slowLimits()), withHandler(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			got <- upload{proto: r.Proto, size: len(body), err: err}

			write(w, "ok")
		}))

		c := dialUnbound(t, e, e.caPool())
		send(
			t,
			c,
			fmt.Sprintf("POST /v1/items HTTP/1.1\r\nHost: %s:%s\r\nConnection: close\r\nContent-Length: %d\r\n\r\n",
				testHost, portOf(e), slowParts),
		)

		for range slowParts {
			pause(t, slowPause)
			send(t, c, "x")
		}

		resp, err := http.ReadResponse(newReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}

		if err = resp.Body.Close(); err != nil || resp.StatusCode != http.StatusOK {
			t.Errorf("the upload = %d, %v; want 200", resp.StatusCode, err)
		}

		if u := <-got; u.proto != "HTTP/2.0" || u.size != slowParts || u.err != nil {
			t.Errorf("the host got %d bytes over %s, %v; want %d over HTTP/2.0", u.size, u.proto, u.err, slowParts)
		}
	})
}

// TestStalledDownloadEnds checks that a host that answers the pings but stops in
// the middle of an answer does not keep the request open.
//
// Guard under test: the idle limit of the connection of the client.
func TestStalledDownloadEnds(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		ended := make(chan error, 1)
		e := newPipeEnv(t, withLimits(slowLimits()), withHandler(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 2*slowIdle)
			defer cancel()

			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Errorf("flush: %v", err)
			}

			<-ctx.Done()
			ended <- ctx.Err()
		}))

		c := dialUnbound(t, e, e.caPool())
		send(t, c, "GET /v1/items HTTP/1.1\r\nHost: "+testHost+":"+portOf(e)+"\r\n\r\n")

		if err := <-ended; !errors.Is(err, context.Canceled) {
			t.Errorf("the stalled request = %v after %v, want an end by the job proxy", err, 2*slowIdle)
		}
	})
}

// unboundStatus sends one request on its own connection and returns the status.
func unboundStatus(t *testing.T, e *env) int {
	t.Helper()

	c := dialUnbound(t, e, e.caPool())
	send(t, c, "GET /v1/items HTTP/1.1\r\nHost: "+testHost+":"+portOf(e)+"\r\nConnection: close\r\n\r\n")

	resp, err := http.ReadResponse(newReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}

	if err = resp.Body.Close(); err != nil {
		t.Errorf("close the body: %v", err)
	}

	return resp.StatusCode
}

// TestIdleConnDeadlines checks the time at which a read and a write end when the
// peer does nothing: the idle limit, or the deadline of the owner when that is
// earlier. A deadline after the idle limit does not extend it.
//
// Guards under test: the limits in Read and Write, and readEnd and writeEnd.
func TestIdleConnDeadlines(t *testing.T) {
	t.Parallel()

	read := func(c net.Conn) error {
		if _, err := c.Read(make([]byte, 1)); err != nil {
			return fmt.Errorf("read: %w", err)
		}

		return nil
	}
	write := func(c net.Conn) error {
		if _, err := c.Write([]byte("x")); err != nil {
			return fmt.Errorf("write: %w", err)
		}

		return nil
	}

	for name, tt := range map[string]struct {
		set  func(c net.Conn, t time.Time) error
		end  time.Duration
		call func(c net.Conn) error
		want time.Duration
	}{
		"read, no deadline":         {nil, 0, read, slowIdle},
		"read, early deadline":      {net.Conn.SetReadDeadline, time.Second, read, time.Second},
		"read, late deadline":       {net.Conn.SetReadDeadline, time.Hour, read, slowIdle},
		"read, deadline for both":   {net.Conn.SetDeadline, time.Second, read, time.Second},
		"read, deadline of a write": {net.Conn.SetWriteDeadline, time.Second, read, slowIdle},
		"write, no deadline":        {nil, 0, write, slowIdle},
		"write, early deadline":     {net.Conn.SetWriteDeadline, time.Second, write, time.Second},
		"write, past deadline":      {net.Conn.SetWriteDeadline, -time.Second, write, 0},
		"write, late deadline":      {net.Conn.SetWriteDeadline, time.Hour, write, slowIdle},
		"write, deadline for both":  {net.Conn.SetDeadline, time.Second, write, time.Second},
		"write, deadline of a read": {net.Conn.SetReadDeadline, time.Second, write, slowIdle},
	} {
		synctest.Test(t, func(t *testing.T) {
			inner, peer := net.Pipe()
			c := proxy.NewIdleConnForTest(inner, slowIdle)
			if tt.set != nil {
				if err := tt.set(c, bubbleStart().Add(tt.end)); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}

			endsAfter(t, name, func() error { return tt.call(c) }, tt.want)

			if err := errors.Join(c.Close(), peer.Close()); err != nil {
				t.Errorf("%s: close: %v", name, err)
			}
		})
	}
}

// endsAfter checks that call ends with a timeout after want, and not before it.
func endsAfter(t *testing.T, name string, call func() error, want time.Duration) {
	t.Helper()

	ended := make(chan error, 1)

	go func() { ended <- call() }()

	if want > 0 {
		pause(t, want-time.Millisecond)
		synctest.Wait()

		if len(ended) != 0 {
			t.Errorf("%s ended before %v", name, want)
		}

		pause(t, time.Millisecond)
	}

	synctest.Wait()

	if len(ended) == 0 {
		t.Errorf("%s waits after %v", name, want)
	}

	if err := <-ended; !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("%s = %v, want a timeout", name, err)
	}
}

// bubbleStart is the time at which the clock of each synctest bubble starts.
func bubbleStart() time.Time { return time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC) }

// TestTunnelHostStopsReading checks that a tunnel ends when the host takes no
// more bytes. The step still sends, so only the limits of the host side end it.
//
// Guard under test: the idle limit of the host side of a tunnel.
func TestTunnelHostStopsReading(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		const body = 1 << 20

		over := make(chan struct{})

		e := newPipeEnv(t, withRules(tunnelRules), withLimits(slowLimits()),
			withHandler(func(http.ResponseWriter, *http.Request) { <-over }))

		c := dialUnbound(t, e, e.up.pool)
		sent := make(chan bool, 1)

		go func() {
			sent <- trySend(c, fmt.Sprintf("POST /v1/items HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n\r\n%s",
				testHost, body, strings.Repeat("x", body)))
		}()

		pause(t, slowIdle+slowPause)
		synctest.Wait()

		if len(sent) == 0 {
			t.Error("the tunnel waits for a host that takes no bytes")

			if err := e.p.Close(); err != nil {
				t.Errorf("close: %v", err)
			}
		}

		if <-sent {
			t.Error("the host took the whole body")
		}

		// The server of net/http waits for half a second before it closes a
		// connection with an unread body.
		close(over)
		pause(t, time.Second)
	})
}
