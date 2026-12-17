package dustpan_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/setting"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// lockedBuffer is a log sink that the server writes and the test reads. Both
// hold one lock, so the order of a log line and its check is race-free.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// Write appends p to the buffer.
func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	n, err := b.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("write log buffer: %w", err)
	}

	return n, nil
}

// String answers the text that the buffer holds.
func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// policyOf builds a tlspolicy.Policy for the test, and fails the test when the
// keys are not valid.
func policyOf(t *testing.T, allowAll bool, keys ...string) tlspolicy.Policy {
	t.Helper()

	p, err := tlspolicy.New(allowAll, keys)
	if err != nil {
		t.Fatalf("tlspolicy.New: %v", err)
	}

	return p
}

// TestListenerTLSVersion proves the minimum version of the listener: TLS 1.3
// by default, TLS 1.2 only when the policy allows it for all connections. A
// destination key for the server host does not change the listener. A failed
// handshake on the version writes one log line with the four fields.
func TestListenerTLSVersion(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	cert := writeTestCertificate(t, certPath, keyPath)

	pool := x509.NewCertPool()
	pool.AddCert(cert)

	tls12Only := tlsVersionCase{
		name: "TLS 1.2 only", minVersion: tls.VersionTLS12, maxVersion: tls.VersionTLS12, wantFail: true,
	}
	tls12Allowed := tls12Only
	tls12Allowed.wantFail = false

	tls13Only := tlsVersionCase{
		name: "TLS 1.3 only", minVersion: tls.VersionTLS13, maxVersion: tls.VersionTLS13, wantFail: false,
	}

	tests := []struct {
		name   string
		policy func(addr string) tlspolicy.Policy
		cases  []tlsVersionCase
		// refusedLogged is true when a handshake of this server must write the
		// refusal line.
		refusedLogged bool
	}{
		{
			name:          "no option",
			policy:        func(string) tlspolicy.Policy { return tlspolicy.Policy{} },
			cases:         []tlsVersionCase{tls12Only, tls13Only},
			refusedLogged: true,
		},
		{
			name:          "destination key for the server host",
			policy:        func(addr string) tlspolicy.Policy { return policyOf(t, false, addr) },
			cases:         []tlsVersionCase{tls12Only, tls13Only},
			refusedLogged: true,
		},
		{
			name:          "all connections",
			policy:        func(string) tlspolicy.Policy { return policyOf(t, true) },
			cases:         []tlsVersionCase{tls12Allowed, tls13Only},
			refusedLogged: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ln := openTestListener(t)
			addr := ln.Addr().String()

			logs := &lockedBuffer{mu: sync.Mutex{}, buf: bytes.Buffer{}}
			logger := slog.New(slog.NewTextHandler(logs, nil))

			srv := newServerWithOptions(
				t,
				addr,
				dustpan.WithTLS(certPath, keyPath),
				dustpan.WithTLSPolicy(tc.policy(addr)),
				dustpan.WithLogger(logger),
				dustpan.WithListener(ln),
			)

			ctx, cancel := context.WithCancel(t.Context())
			done := runServer(ctx, srv)

			t.Cleanup(func() {
				cancel()

				if err := <-done; err != nil {
					t.Errorf("run: %v", err)
				}
			})

			waitForTCP(t, addr)

			for _, c := range tc.cases {
				checkTLSVersion(t, pool, addr, c)
			}

			if tc.refusedLogged {
				checkRefusalLog(t, logs.String())
			} else {
				checkNoRefusalLog(t, logs.String())
			}
		})
	}
}

// checkRefusalLog checks the line of a handshake that fails on the version: it
// names the listener, the client, the highest version of the client and the
// setting.
func checkRefusalLog(t *testing.T, out string) {
	t.Helper()

	fields := []string{
		"TLS handshake refused", "listener=", "client=", "client_max_version=", "setting=--allow-tls12",
	}

	for _, field := range fields {
		if !strings.Contains(out, field) {
			t.Fatalf("log does not hold %q:\n%s", field, out)
		}
	}
}

// checkNoRefusalLog checks that the log holds no line of a refused handshake.
func checkNoRefusalLog(t *testing.T, out string) {
	t.Helper()

	if strings.Contains(out, "TLS handshake refused") {
		t.Fatalf("log holds a refusal line, want none:\n%s", out)
	}
}

// TestListenerNegotiatesHTTP2 proves that the TLS listener offers h2 and
// http/1.1 and selects h2 for a client that offers both.
func TestListenerNegotiatesHTTP2(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	cert := writeTestCertificate(t, certPath, keyPath)

	pool := x509.NewCertPool()
	pool.AddCert(cert)

	ln := openTestListener(t)
	addr := ln.Addr().String()

	srv := newServerWithOptions(t, addr, dustpan.WithTLS(certPath, keyPath), dustpan.WithListener(ln))

	ctx, cancel := context.WithCancel(t.Context())
	done := runServer(ctx, srv)

	t.Cleanup(func() {
		cancel()

		if err := <-done; err != nil {
			t.Errorf("run: %v", err)
		}
	})

	waitForTCP(t, addr)

	tests := []struct {
		name   string
		protos []string
		want   string
	}{
		{"client offers h2 and http/1.1", []string{"h2", "http/1.1"}, "h2"},
		{"client offers http/1.1 only", []string{"http/1.1"}, "http/1.1"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := negotiatedProtocol(t, pool, addr, tc.protos); got != tc.want {
				t.Errorf("negotiated protocol %q, want %q", got, tc.want)
			}
		})
	}
}

// negotiatedProtocol dials addr with TLS 1.3, offers protos and answers the
// application protocol that the server selects.
func negotiatedProtocol(t *testing.T, pool *x509.CertPool, addr string, protos []string) string {
	t.Helper()

	dialer := &tls.Dialer{
		NetDialer: nil,
		Config:    &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13, NextProtos: protos},
	}

	conn, err := dialer.DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	}()

	tlsConn, ok := conn.(*tls.Conn)
	if !ok {
		t.Fatalf("connection is %T, want *tls.Conn", conn)
	}

	return tlsConn.ConnectionState().NegotiatedProtocol
}

func TestTLSSettingsAPI(t *testing.T) {
	t.Parallel()
	const key = "tls.allowTLS12"
	const destinations = "tls.tls12Destinations"
	static := settingtest.StaticMap{
		key:          {Source: setting.SourceFlag, Value: "true", By: "--allow-tls12"},
		destinations: {Source: setting.SourceFlag, Value: "ldap.example:636", By: "--tls12-destinations"},
	}
	p := newPorts(t)
	opts := append(fullServerOptions(t, p.st, p.blobs, p.authn),
		dustpan.WithSettings(p.st.SettingStore(), cli.SettingDeclarations(), static),
		dustpan.WithIdempotencyStore(p.st.Idempotency(testWrapper(t))),
	)
	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(startedHandler(t, srv))
	t.Cleanup(ts.Close)

	doc, etag := readSettings(t, ts.URL)
	for name, want := range map[string]any{key: true, destinations: "ldap.example:636"} {
		item := itemOf(t, doc, name)
		if item.Value != want || item.Source != "flag" || item.DatabaseLayer {
			t.Fatalf("%s = %+v, want %v from flag with no database layer", name, item, want)
		}
	}

	status, body := patchSettings(t, ts.URL, etag, `{"tls.allowTLS12":false}`)
	if status != http.StatusConflict || !strings.Contains(body, `"errorCode":"settings.static-only"`) {
		t.Fatalf("PATCH = %d %s, want 409 settings.static-only", status, body)
	}
	after, _ := readSettings(t, ts.URL)
	if itemOf(t, after, key) != itemOf(t, doc, key) || after.Revision != doc.Revision {
		t.Fatal("refused patch changed the TLS setting or revision")
	}
}
