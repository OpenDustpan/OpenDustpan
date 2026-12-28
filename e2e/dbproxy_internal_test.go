//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// proxyTestTimeout bounds each read and dial of the proxy test.
const proxyTestTimeout = 5 * time.Second

// startEchoServer listens on loopback and echoes each line back on every
// connection. It answers the address and stops when the test ends.
func startEchoServer(t *testing.T) string {
	t.Helper()

	//nolint:exhaustruct_v5 // The test listens with defaults; only the network and address matter.
	lc := &net.ListenConfig{}

	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo server: %v", err)
	}

	var wg sync.WaitGroup

	wg.Go(func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}

			wg.Go(func() {
				defer conn.Close() //nolint:errcheck // The echo ends; the result is not checked.

				_, _ = io.Copy(conn, conn) //nolint:errcheck // A copy error only ends the echo.
			})
		}
	})

	t.Cleanup(func() {
		_ = listener.Close() //nolint:errcheck // The test ends; the result is not checked.
		wg.Wait()
	})

	return listener.Addr().String()
}

// dialProxy dials the proxy on port.
func dialProxy(t *testing.T, port string) net.Conn {
	t.Helper()

	//nolint:exhaustruct_v5 // The dialer needs only a timeout; the rest stays zero.
	dialer := &net.Dialer{Timeout: proxyTestTimeout}

	conn, err := dialer.DialContext(t.Context(), "tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}

	t.Cleanup(func() { _ = conn.Close() }) //nolint:errcheck // The test ends; the result is not checked.

	return conn
}

// echoes reports whether conn answers one line with the same line.
func echoes(t *testing.T, conn net.Conn, line string) bool {
	t.Helper()

	if err := conn.SetDeadline(time.Now().Add(proxyTestTimeout)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}

	if _, err := io.WriteString(conn, line+"\n"); err != nil {
		return false
	}

	got, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return false
	}

	return got == line+"\n"
}

// closedByPeer reports whether a read on conn ends because the peer closed
// it, and not because the deadline passed.
func closedByPeer(t *testing.T, conn net.Conn) bool {
	t.Helper()

	if err := conn.SetReadDeadline(time.Now().Add(proxyTestTimeout)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}

	buf := make([]byte, 1)

	_, err := conn.Read(buf)

	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}

	return err != nil
}

// portIsBound reports whether another listener cannot bind port, that is,
// whether the proxy still holds it.
func portIsBound(ctx context.Context, t *testing.T, port string) bool {
	t.Helper()

	//nolint:exhaustruct_v5 // The probe listens with defaults; only the network and address matter.
	lc := &net.ListenConfig{}

	listener, err := lc.Listen(ctx, "tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		return true
	}

	_ = listener.Close() //nolint:errcheck // The probe only tests the bind.

	return false
}

// TestDBProxyPauseKeepsThePort proves that a pause drops the live
// connections and closes new ones at once, that the proxy keeps its port
// while paused, and that a resume forwards again on the same port (issue
// 391). No listener is closed and bound again.
func TestDBProxyPauseKeepsThePort(t *testing.T) {
	t.Parallel()

	target := startEchoServer(t)
	proxy, _ := startDBProxy(t.Context(), t, "postgres://user@"+target+"/db")
	port := proxy.port

	live := dialProxy(t, port)
	if !echoes(t, live, "before") {
		t.Fatal("proxy does not forward before the pause")
	}

	proxy.Pause()

	if !closedByPeer(t, live) {
		t.Fatal("pause left a live connection open")
	}

	if !closedByPeer(t, dialProxy(t, port)) {
		t.Fatal("paused proxy did not close a new connection")
	}

	if !portIsBound(t.Context(), t, port) {
		t.Fatalf("paused proxy released port %s", port)
	}

	proxy.Resume()

	if proxy.port != port {
		t.Fatalf("resume moved the proxy from port %s to %s", port, proxy.port)
	}

	if !echoes(t, dialProxy(t, port), "after") {
		t.Fatal("proxy does not forward after the resume")
	}
}

// TestDBProxyHold keeps a connection open across a hold and opens a second
// one during it. A timeout is essential: a reset would wake the client.
func TestDBProxyHold(t *testing.T) {
	t.Parallel()

	proxy, _ := startDBProxy(t.Context(), t, "postgres://user@"+startEchoServer(t)+"/db")
	live := dialProxy(t, proxy.port)
	if !echoes(t, live, "before") {
		t.Fatal("proxy did not forward before the hold")
	}

	proxy.Hold()
	proxy.Hold()
	fresh := dialProxy(t, proxy.port)
	for _, conn := range []net.Conn{live, fresh} {
		writeHeld(t, conn)
		wantSilent(t, conn)
	}

	proxy.Resume()
	for _, conn := range []net.Conn{live, fresh} {
		wantHeld(t, conn)
		if !echoes(t, conn, "after") {
			t.Fatal("proxy did not forward after the hold")
		}
	}

	proxy.Hold()
	writeHeld(t, live)
	wantSilent(t, live)
	proxy.Pause()
	if !closedByPeer(t, live) || !closedByPeer(t, fresh) {
		t.Fatal("pause did not close the held connections")
	}
}

// TestDBProxyHoldsBothDirections checks each side independently. An echo
// alone would also stop if the proxy held only one direction.
func TestDBProxyHoldsBothDirections(t *testing.T) {
	t.Parallel()

	//nolint:exhaustruct_v5 // The test listens with defaults on loopback.
	lc := &net.ListenConfig{}
	listener, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	defer listener.Close() //nolint:errcheck // The test ends; the result is not checked.

	proxy, _ := startDBProxy(t.Context(), t, "postgres://user@"+listener.Addr().String()+"/db")
	client := dialProxy(t, proxy.port)
	stop := time.AfterFunc(proxyTestTimeout, func() {
		_ = listener.Close() //nolint:errcheck // Unblock Accept on timeout.
	})
	defer stop.Stop()

	server, err := listener.Accept()
	if err != nil {
		t.Fatalf("accept: %v", err)
	}

	defer server.Close() //nolint:errcheck // The test ends; the result is not checked.

	proxy.Hold()
	writeHeld(t, client)
	writeHeld(t, server)
	wantSilent(t, client)
	wantSilent(t, server)
	proxy.Resume()
	wantHeld(t, server)
	wantHeld(t, client)

	proxy.Hold()
	writeHeld(t, server)
	wantSilent(t, client)
	proxy.shutdown()
	if !closedByPeer(t, client) {
		t.Fatal("shutdown left the held connection open")
	}
}

const heldLine = "held\n"

func writeHeld(t *testing.T, conn net.Conn) {
	t.Helper()

	if err := conn.SetWriteDeadline(time.Now().Add(proxyTestTimeout)); err != nil {
		t.Fatalf("set write deadline: %v", err)
	}

	if _, err := io.WriteString(conn, heldLine); err != nil {
		t.Fatalf("write during hold: %v", err)
	}
}

func wantSilent(t *testing.T, conn net.Conn) {
	t.Helper()

	const quiet = 100 * time.Millisecond
	if err := conn.SetReadDeadline(time.Now().Add(quiet)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}

	var buf [1]byte
	n, err := conn.Read(buf[:])

	var netErr net.Error
	if n != 0 || !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Fatalf("read during hold = %d, %v, want a timeout with no bytes", n, err)
	}
}

func wantHeld(t *testing.T, conn net.Conn) {
	t.Helper()

	if err := conn.SetReadDeadline(time.Now().Add(proxyTestTimeout)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}

	got, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || got != heldLine {
		t.Fatalf("read after hold = %q, %v, want %q", got, err, heldLine)
	}
}
