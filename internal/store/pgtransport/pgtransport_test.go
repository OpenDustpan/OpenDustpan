package pgtransport_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/fakecred"
	"opendustpan.org/opendustpan/internal/store/pgtransport"
)

// writeCA writes the CA certificate of a test TLS server in PEM to a file of
// a temporary directory and answers its path.
func writeCA(t *testing.T) string {
	t.Helper()

	srv := httptest.NewTLSServer(nil)
	defer srv.Close()

	block := &pem.Block{Type: "CERTIFICATE", Headers: nil, Bytes: srv.Certificate().Raw}

	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

// TestTransportOfClassifiesEachHost sends each sslmode, a Unix socket and URLs
// with more hosts to the classifier alone. Each fallback mode fails with
// ErrFallback and names the mode and the host.
func TestTransportOfClassifiesEachHost(t *testing.T) {
	t.Parallel()

	ca := writeCA(t)

	for _, tc := range []struct {
		name     string
		url      string
		mode     pgtransport.Mode
		host     string
		fallback string
	}{
		{"verify-full", "postgres://db.example/app?sslmode=verify-full", pgtransport.ModeVerifyFull, "db.example:5432", ""},
		{
			"verify-full with a private CA", "postgres://db.example/app?sslmode=verify-full&sslrootcert=" + ca,
			pgtransport.ModeVerifyFull, "db.example:5432", "",
		},
		{
			"verify-full on an IP address", "postgres://192.0.2.10/app?sslmode=verify-full",
			pgtransport.ModeVerifyFull, "192.0.2.10:5432", "",
		},
		{"verify-ca", "postgres://db.example/app?sslmode=verify-ca", pgtransport.ModeVerifyCA, "db.example:5432", ""},
		{"require", "postgres://db.example/app?sslmode=require", pgtransport.ModeRequire, "db.example:5432", ""},
		{
			"require with sslrootcert", "postgres://db.example/app?sslmode=require&sslrootcert=" + ca,
			pgtransport.ModeVerifyCA, "db.example:5432", "",
		},
		{
			"require with sslrootcert=system", "postgres://db.example/app?sslmode=require&sslrootcert=system",
			pgtransport.ModeVerifyFull, "db.example:5432", "",
		},
		{
			"require with no SNI", "postgres://db.example/app?sslmode=require&sslsni=0",
			pgtransport.ModeRequire, "db.example:5432", "",
		},
		{"disable", "postgres://db.example/app?sslmode=disable", pgtransport.ModeDisable, "db.example:5432", ""},
		{"unix socket", "postgres:///app?host=/var/run/postgresql", pgtransport.ModeUnixSocket, "/var/run/postgresql", ""},
		{
			"unix socket with verify-full", "postgres:///app?host=/var/run/postgresql&sslmode=verify-full",
			pgtransport.ModeUnixSocket, "/var/run/postgresql", "",
		},
		{
			"direct negotiation with no sslmode", "postgres://db.example/app?sslnegotiation=direct",
			pgtransport.ModeRequire, "db.example:5432", "",
		},
		{
			"two hosts, verify-full", "postgres://one.example,two.example/app?sslmode=verify-full",
			pgtransport.ModeVerifyFull, "one.example:5432", "",
		},
		{"upper-case host", "postgres://DB.Example/app?sslmode=verify-full", pgtransport.ModeVerifyFull, "db.example:5432", ""},
		{
			"conflicting sslmode, the last one is weaker", "postgres://db.example/app?sslmode=verify-full&sslmode=disable",
			pgtransport.ModeDisable, "db.example:5432", "",
		},
		{
			"conflicting sslmode, the last one is stronger",
			"postgres://db.example/app?sslmode=disable&sslmode=verify-full",
			pgtransport.ModeVerifyFull, "db.example:5432", "",
		},
		{
			"ssl=true after sslmode=disable", "postgres://db.example/app?sslmode=disable&ssl=true",
			pgtransport.ModeRequire, "db.example:5432", "",
		},
		{"prefer", "postgres://db.example/app?sslmode=prefer", "", "", "prefer"},
		{"allow", "postgres://db.example/app?sslmode=allow", "", "", "allow"},
		{"no sslmode", "postgres://db.example/app", "", "", "prefer"},
		{"prefer on the second host", "postgres://one.example,two.example:5433/app?sslmode=prefer", "", "", "prefer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkParse(t, tc.url, tc.mode, tc.host, tc.fallback)
		})
	}
}

// checkParse parses url and checks the answer: a fallback with the mode
// fallback when it is set, else the mode and the host.
func checkParse(t *testing.T, url string, mode pgtransport.Mode, host, fallback string) {
	t.Helper()

	got, err := pgtransport.Parse(url)
	if fallback != "" {
		refused, ok := errors.AsType[*pgtransport.FallbackError](err)
		if !errors.Is(err, pgtransport.ErrFallback) || !ok || refused.Mode != fallback {
			t.Fatalf("err = %v, want a fallback with mode %s", err, fallback)
		}

		if !strings.Contains(err.Error(), "sslmode=verify-full") {
			t.Fatalf("the error does not name the fix: %v", err)
		}

		return
	}

	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if got.Mode != mode || got.Host != host {
		t.Fatalf("Parse = %+v, want mode %s host %s", got, mode, host)
	}

	if got.Verified() != (mode == pgtransport.ModeVerifyFull) {
		t.Fatalf("Verified = %v for mode %s", got.Verified(), got.Mode)
	}
}

// TestParseRefusesABadRootCA sends a URL whose sslrootcert file is missing or
// holds no certificate. The parse fails, also with sslmode verify-full, and
// the error does not hold the password of the URL.
func TestParseRefusesABadRootCA(t *testing.T) {
	t.Parallel()

	notPEM := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(notPEM, []byte("no certificate"), 0o600); err != nil {
		t.Fatal(err)
	}

	missing := filepath.Join(t.TempDir(), "missing.pem")

	for _, file := range []string{missing, notPEM} {
		url := fakecred.URL("postgres", "app", "hunter2", "db.example", "app") +
			"?sslmode=verify-full&sslrootcert=" + file

		got, err := pgtransport.Parse(url)
		if err == nil {
			t.Fatalf("%s: Parse = %+v, want an error", file, got)
		}

		if got.Verified() || strings.Contains(err.Error(), "hunter2") {
			t.Fatalf("%s: got %+v, err %v", file, got, err)
		}
	}
}

// TestTransportOfReadsTheEnvironment shows that the check reads the
// configuration that pgx parses: PGSSLMODE counts for a URL that names no
// sslmode. The subtests set the environment, so they do not run in parallel.
func TestTransportOfReadsTheEnvironment(t *testing.T) {
	for _, tc := range []struct {
		env  string
		mode pgtransport.Mode
		err  error
	}{
		{"verify-full", pgtransport.ModeVerifyFull, nil},
		{"disable", pgtransport.ModeDisable, nil},
		{"prefer", "", pgtransport.ErrFallback},
		{"allow", "", pgtransport.ErrFallback},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Setenv("PGSSLMODE", tc.env)

			got, err := pgtransport.Parse("postgres://db.example/app")
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}

			if got.Mode != tc.mode {
				t.Fatalf("mode = %s, want %s", got.Mode, tc.mode)
			}
		})
	}
}

// TestTransportOfFailsClosedOnAShapeNoURLMakes gives the classifier
// configurations that no URL makes. Each one fails closed, and a host name
// with a control character adds no line to the error.
func TestTransportOfFailsClosedOnAShapeNoURLMakes(t *testing.T) {
	t.Parallel()

	parse := func(t *testing.T, url string) *pgconn.Config {
		t.Helper()

		cfg, err := pgconn.ParseConfig(url)
		if err != nil {
			t.Fatal(err)
		}

		return cfg
	}

	if _, err := pgtransport.Of(nil); !errors.Is(err, pgtransport.ErrUnknown) {
		t.Fatalf("nil configuration: err = %v", err)
	}

	for _, tc := range []struct {
		name   string
		config *tls.Config
	}{
		{"no host name check and no chain check", &tls.Config{InsecureSkipVerify: false, ServerName: ""}},
		{"a connection check", &tls.Config{ServerName: "db.example", VerifyConnection: func(tls.ConnectionState) error { return nil }}},
		{"a chain check with the host name check", &tls.Config{
			ServerName: "db.example", SessionTicketsDisabled: true,
			VerifyPeerCertificate: func([][]byte, [][]*x509.Certificate) error { return nil },
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := parse(t, "postgres://db.example/app?sslmode=verify-full")
			cfg.TLSConfig = tc.config

			if _, err := pgtransport.Of(cfg); !errors.Is(err, pgtransport.ErrUnknown) {
				t.Fatalf("err = %v, want ErrUnknown", err)
			}
		})
	}

	mixed := parse(t, "postgres://one.example/app?sslmode=verify-full")
	mixed.Fallbacks = []*pgconn.FallbackConfig{
		{Host: "two.example", Port: 5432, TLSConfig: &tls.Config{ServerName: "two.example"}},
		nil,
		{Host: "two.example", Port: 5432, TLSConfig: nil},
	}

	if _, err := pgtransport.Of(mixed); !errors.Is(err, pgtransport.ErrFallback) ||
		!strings.Contains(err.Error(), "two.example:5432") {
		t.Fatalf("mixed second host: err = %v", err)
	}

	weaker := parse(t, "postgres://one.example/app?sslmode=verify-full")
	weaker.Fallbacks = []*pgconn.FallbackConfig{{Host: "two.example", Port: 5432, TLSConfig: nil}}

	got, err := pgtransport.Of(weaker)
	if err != nil || got.Mode != pgtransport.ModeDisable || got.Host != "two.example:5432" {
		t.Fatalf("second host on disable: got %+v, err %v", got, err)
	}

	injected := parse(t, "postgres://db.example/app?sslmode=disable")
	injected.Host = "db.example\nlevel=ERROR"
	injected.Fallbacks = []*pgconn.FallbackConfig{
		{Host: "db.example\nlevel=ERROR", Port: 5432, TLSConfig: &tls.Config{ServerName: "db.example"}},
	}

	_, err = pgtransport.Of(injected)
	if !errors.Is(err, pgtransport.ErrFallback) || strings.ContainsAny(err.Error(), "\r\n") {
		t.Fatalf("control character: err = %q", err)
	}
}
