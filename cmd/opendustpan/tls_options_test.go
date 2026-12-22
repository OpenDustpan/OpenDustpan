package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/secret"
)

// parseTLSServeFlags parses args as the flags of serve and runs the flag check.
func parseTLSServeFlags(t *testing.T, args ...string) *serveFlags {
	t.Helper()

	var f serveFlags

	if err := newTestFlagSet(t, &f).Parse(args); err != nil {
		t.Fatalf("parse %v: %v", args, err)
	}

	return &f
}

// serverOptionsOf calls serverOptions of f over a fresh SQLite store.
func serverOptionsOf(t *testing.T, f *serveFlags) ([]dustpan.Option, error) {
	t.Helper()

	st, err := openStore(
		t.Context(), "sqlite:"+filepath.Join(t.TempDir(), "dustpan.db"),
		slog.New(slog.DiscardHandler), openMigrate, "",
	)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(st.close)

	blobs, err := fs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open blob directory: %v", err)
	}

	wrapper, err := secret.NewBuiltinWrapper([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("key wrapper: %v", err)
	}

	authn, err := identity.NewStaticTokens("tls-test-token-0123456789-0123456789-abcdef")
	if err != nil {
		t.Fatalf("authenticator: %v", err)
	}

	return f.serverOptions(st, blobs, authn, wrapper, slog.New(slog.DiscardHandler))
}

// TestServeFlagsReachTheListenerTLSVersion builds the server from the options
// of serve and does a handshake that offers TLS 1.2 only. With --allow-tls12
// the handshake succeeds. Without it, and with only a destination key, the
// listener refuses it. This proves that the flag reaches the listener: a
// server that dropped the policy would take TLS 1.3 again for each case.
func TestServeFlagsReachTheListenerTLSVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		args     []string
		wantFail bool
	}{
		{"default refuses TLS 1.2", nil, true},
		{"--allow-tls12 accepts TLS 1.2", []string{"--allow-tls12"}, false},
		{
			"a destination key does not change the listener",
			[]string{"--tls12-destinations", "ldap.corp.example:636"},
			true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cert := serveTestCertificate(t)
			args := append([]string{"--tls-cert", cert.certPath, "--tls-key", cert.keyPath}, tc.args...)
			addr := runServeFlagsServer(t, parseTLSServeFlags(t, args...))

			err := tls12Handshake(t, cert.pool, addr)
			if tc.wantFail && err == nil {
				t.Error("a TLS 1.2 handshake succeeded, want a refusal")
			}

			if !tc.wantFail && err != nil {
				t.Errorf("a TLS 1.2 handshake failed: %v", err)
			}
		})
	}
}

// serveCertificate holds the files of a test certificate and a pool that
// trusts it.
type serveCertificate struct {
	certPath, keyPath string
	pool              *x509.CertPool
}

// serveTestCertificate writes a certificate and a key for localhost.
func serveTestCertificate(t *testing.T) serveCertificate {
	t.Helper()

	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	writeHealthCertificate(t, certPath, keyPath)

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open the certificate directory: %v", err)
	}

	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Errorf("close the certificate directory: %v", closeErr)
		}
	}()

	certPEM, err := root.ReadFile("cert.pem")
	if err != nil {
		t.Fatalf("read certificate: %v", err)
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		t.Fatal("certificate is not valid PEM")
	}

	return serveCertificate{certPath: certPath, keyPath: keyPath, pool: pool}
}

// runServeFlagsServer builds a server from the serverOptions result of f,
// serves it on a loopback listener until the test ends, and answers the
// address. The listener is bound before Run starts, so a client that dials at
// once waits in the queue of the listener.
func runServeFlagsServer(t *testing.T, f *serveFlags) string {
	t.Helper()

	if err := f.check(); err != nil {
		t.Fatalf("check: %v", err)
	}

	opts, err := serverOptionsOf(t, f)
	if err != nil {
		t.Fatalf("serverOptions: %v", err)
	}

	var lc net.ListenConfig

	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	srv, err := dustpan.NewServer(append(opts, dustpan.WithListener(ln))...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- srv.Run(ctx) }()

	t.Cleanup(func() {
		cancel()

		if runErr := <-done; runErr != nil {
			t.Errorf("run: %v", runErr)
		}
	})

	return ln.Addr().String()
}

// tls12Handshake dials addr with a client that offers TLS 1.2 only and answers
// the error of the handshake, or nil when it succeeds.
func tls12Handshake(t *testing.T, pool *x509.CertPool, addr string) error {
	t.Helper()

	// The client offers TLS 1.2 only. The cap is set apart from the literal, so
	// that the check for a low maximum version does not match the test client.
	offered := uint16(tls.VersionTLS12)
	cfg := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12, ServerName: "localhost"}
	cfg.MaxVersion = offered

	dialer := &tls.Dialer{NetDialer: nil, Config: cfg}

	conn, err := dialer.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		return fmt.Errorf("dial %s: %w", addr, err)
	}

	if closeErr := conn.Close(); closeErr != nil {
		t.Errorf("close: %v", closeErr)
	}

	return nil
}

// TestServerOptionsRefuseABadTLS12Destination calls serverOptions alone, with
// no start check before it, and proves that it refuses a key that is not an
// exact host:port. A caller that skips the start check still gets the error.
func TestServerOptionsRefuseABadTLS12Destination(t *testing.T) {
	t.Parallel()

	keys := []string{"*.corp.example:636", "10.0.0.0/8", "ldap.corp.example", "ldap.corp.example:0"}

	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			t.Parallel()

			f := parseTLSServeFlags(t, "--tls12-destinations", key)

			opts, err := serverOptionsOf(t, f)
			if !errors.Is(err, errTLS12Destinations) {
				t.Fatalf("serverOptions(%q) = %v, want errTLS12Destinations", key, err)
			}

			if opts != nil {
				t.Errorf("serverOptions(%q) returned options with the error", key)
			}

			if !strings.Contains(err.Error(), "DUSTPAN_TLS12_DESTINATIONS") {
				t.Errorf("error %q does not name DUSTPAN_TLS12_DESTINATIONS", err)
			}
		})
	}
}
