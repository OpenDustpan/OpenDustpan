package proxy_test

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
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
	// holds back the last bytes of a response, so a part is larger than those.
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
// Guard under test: moved in idleConn. Without it, the job proxy ends the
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
