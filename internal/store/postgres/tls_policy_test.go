package postgres_test

import (
	"crypto/tls"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func TestOpenRefusesTLS12ByDefault(t *testing.T) {
	t.Parallel()
	u, err := url.Parse(isolatedURL(t, baseURL(t)))
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && !ip.IsLoopback() {
		t.Skip("the forwarding test requires a local database")
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	proxyDatabase(t, u, net.JoinHostPort(u.Hostname(), port), tls.VersionTLS12)

	st, err := postgres.Open(t.Context(), u.String())
	if err == nil {
		st.Close()
		t.Fatal("default accepted TLS 1.2")
	}
	if !errors.Is(err, tlspolicy.ErrVersionRefused) || !strings.Contains(err.Error(), u.Host) ||
		!strings.Contains(err.Error(), "--tls12-destinations") {
		t.Fatal("missing destination, flag or TLS version sentinel")
	}

	policy, err := tlspolicy.New(false, []string{u.Host})
	if err != nil {
		t.Fatal(err)
	}
	st, err = postgres.Open(t.Context(), u.String(), postgres.WithTLSPolicy(policy))
	if err != nil {
		t.Fatalf("open with destination key: %v", err)
	}
	st.Close()
}

// TestOpenRefusesAFallbackTransport gives postgres.Open each sslmode that can
// fall back to plain text, with a database that accepts both TLS and plain
// text. Remove the check of Open and the open passes.
func TestOpenRefusesAFallbackTransport(t *testing.T) {
	t.Parallel()

	u, err := url.Parse(isolatedURL(t, baseURL(t)))
	if err != nil {
		t.Fatal("invalid test database URL")
	}

	for _, mode := range []string{"", "prefer", "allow"} {
		t.Run("sslmode "+mode, func(t *testing.T) {
			t.Parallel()

			v := *u
			q := v.Query()
			q.Del("sslmode")
			if mode != "" {
				q.Set("sslmode", mode)
			}
			v.RawQuery = q.Encode()

			st, err := postgres.Open(t.Context(), v.String())
			if err == nil {
				st.Close()
				t.Fatal("the store opened a URL that can fall back to plain text")
			}

			if !errors.Is(err, postgres.ErrTransportFallback) || !strings.Contains(err.Error(), "sslmode=verify-full") {
				t.Fatalf("err = %v, want ErrTransportFallback with the fix", err)
			}
		})
	}
}

// proxyDatabase terminates direct TLS on loopback and forwards PostgreSQL
// traffic to the local test database after the handshake succeeds.
func proxyDatabase(t *testing.T, u *url.URL, upstream string, version uint16) {
	t.Helper()
	cert := httptest.NewTLSServer(nil)
	defer cert.Close()
	path := filepath.Join(t.TempDir(), "ca.pem")
	writeErr := os.WriteFile(
		path,
		pem.EncodeToMemory(&pem.Block{Headers: nil, Type: "CERTIFICATE", Bytes: cert.Certificate().Raw}),
		0o600,
	)
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := &tls.Config{
		Certificates: cert.TLS.Certificates,
		MinVersion:   version,
		MaxVersion:   version,
		NextProtos:   []string{"postgresql"},
	}
	u.Host = ln.Addr().String()
	q := u.Query()
	q.Set("sslnegotiation", "direct")
	q.Set("sslmode", "verify-full")
	q.Set("sslrootcert", path)
	u.RawQuery = q.Encode()
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				forwardDatabase(t, &wg, tls.Server(raw, cfg), upstream)
			})
		}
	})
	t.Cleanup(func() {
		if err := ln.Close(); err != nil {
			t.Error(err)
		}
		wg.Wait()
	})
}

func closeProxyConn(t *testing.T, conn net.Conn) {
	t.Helper()
	if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Error(err)
	}
}

func forwardDatabase(t *testing.T, wg *sync.WaitGroup, conn *tls.Conn, upstream string) {
	t.Helper()
	defer closeProxyConn(t, conn)
	if handshakeErr := conn.HandshakeContext(t.Context()); handshakeErr != nil {
		return
	}
	db, err := new(net.Dialer).DialContext(t.Context(), "tcp", upstream)
	if err != nil {
		t.Error(err)
		return
	}
	defer closeProxyConn(t, db)
	wg.Go(func() {
		if _, err := io.Copy(conn, db); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
	})
	if _, err := io.Copy(db, conn); err != nil && !errors.Is(err, net.ErrClosed) {
		t.Error(err)
	}
}
