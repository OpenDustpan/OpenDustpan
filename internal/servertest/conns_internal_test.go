package servertest

import (
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestProxyCloseCutsTheDatabase proves that a closed proxy cuts an open
// database connection and refuses a new one, so a killed server cannot
// reach the database.
func TestProxyCloseCutsTheDatabase(t *testing.T) {
	t.Parallel()

	base := os.Getenv(EnvURL)
	if base == "" {
		t.Skipf("set %s to run the multi-instance tests", EnvURL)
	}

	p := startProxy(t, base)
	t.Cleanup(p.close)

	conn, err := pgx.Connect(t.Context(), p.url)
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}

	t.Cleanup(func() {
		_ = conn.Close(t.Context()) //nolint:errcheck // The proxy already cut the connection.
	})

	if _, execErr := conn.Exec(t.Context(), "SELECT 1"); execErr != nil {
		t.Fatalf("select through the proxy: %v", execErr)
	}

	p.close()

	if _, execErr := conn.Exec(t.Context(), "SELECT 1"); execErr == nil {
		t.Fatal("select on a cut connection answered no error")
	}

	if again, connErr := pgx.Connect(t.Context(), p.url); connErr == nil {
		_ = again.Close(t.Context()) //nolint:errcheck // The test fails on the connect itself.

		t.Fatal("a new connection through a closed proxy succeeded")
	}
}

// closeAtEnd closes c at the end of the test.
func closeAtEnd(t *testing.T, c io.Closer) {
	t.Helper()

	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
}

// TestCutForwardsNothing proves that the proxy forwards no request after a cut
// starts, also on a connection that the cut did not close yet.
func TestCutForwardsNothing(t *testing.T) {
	t.Parallel()

	var lc net.ListenConfig

	target, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen as the database: %v", err)
	}

	closeAtEnd(t, target)

	p := startProxy(t, "postgres://"+target.Addr().String()+"/db")
	t.Cleanup(p.close)

	var dialer net.Dialer

	server, err := dialer.DialContext(t.Context(), "tcp", p.ln.Addr().String())
	if err != nil {
		t.Fatalf("connect to the proxy: %v", err)
	}

	closeAtEnd(t, server)

	database, err := target.Accept()
	if err != nil {
		t.Fatalf("accept as the database: %v", err)
	}

	closeAtEnd(t, database)

	if err := database.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set the limit of the reads: %v", err)
	}

	if _, err := server.Write([]byte("before")); err != nil {
		t.Fatalf("write before the cut: %v", err)
	}

	got := make([]byte, len("before"))
	if _, err := io.ReadFull(database, got); err != nil || string(got) != "before" {
		t.Fatalf("the database got %q, err %v, want the request before the cut", got, err)
	}

	// The state of a cut that closed no connection yet.
	p.conns.mu.Lock()
	p.conns.closed = true
	p.conns.mu.Unlock()

	if _, err := server.Write([]byte("after")); err != nil {
		t.Fatalf("write after the start of the cut: %v", err)
	}

	if n, err := database.Read(got); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("the database got %q, err %v after the start of the cut, want the end of the connection", got[:n], err)
	}
}
