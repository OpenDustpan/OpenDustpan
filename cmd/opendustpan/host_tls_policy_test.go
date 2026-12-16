package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// tls12Database starts a TLS listener on loopback that speaks only TLS 1.2
// with direct TLS negotiation, as a PostgreSQL server that speaks only TLS 1.2
// does. It answers no PostgreSQL message, so a connection that passes the
// version check fails on the certificate of the listener.
func tls12Database(t *testing.T) string {
	t.Helper()

	// The listener speaks only TLS 1.2: the same version as the minimum.
	version := uint16(tls.VersionTLS12)
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{
		MinVersion: version,
		MaxVersion: version,
		NextProtos: []string{"postgresql"},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	return srv.Listener.Addr().String()
}

// TestHostCreateTempAdminTakesTheTLSSettings proves that the host command
// opens a database that speaks only TLS 1.2 with the key that its error names,
// and refuses it without the key. The run uses the real store open.
func TestHostCreateTempAdminTakesTheTLSSettings(t *testing.T) {
	t.Parallel()

	dest := tls12Database(t)
	dsn := "postgres://" + dest + "/app?sslmode=verify-full&sslnegotiation=direct&connect_timeout=5"

	for _, tc := range []struct {
		name    string
		extra   []string
		refused bool
	}{
		{"no key", nil, true},
		{"key of the database", []string{"--tls12-destinations", dest}, false},
		{"key of another host", []string{"--tls12-destinations", "other.example:5432"}, true},
		{"allow all", []string{"--allow-tls12"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			args := append([]string{"--database", dsn, "--reason", "lost access"}, tc.extra...)
			args = append(args, "alice")
			in := hostIO{stdin: strings.NewReader(""), terminal: false, lookup: envOf(nil)}

			err := hostCreateTempAdminWithIO(t.Context(), args, in, &stdout, &stderr)
			if err == nil {
				t.Fatal("host run against a listener with no database passed")
			}

			if errors.Is(err, tlspolicy.ErrVersionRefused) != tc.refused {
				t.Fatalf("version refusal = %v, want %v", err, tc.refused)
			}

			if tc.refused && !strings.Contains(err.Error(), "--tls12-destinations "+dest) {
				t.Fatalf("the error does not name the key of the database: %v", err)
			}

			var verify *tls.CertificateVerificationError
			if !tc.refused && !errors.As(err, &verify) {
				t.Fatalf("want the certificate check after TLS 1.2, got %v", err)
			}
		})
	}
}

// TestHostRefusesBadTLSKey proves that the host command checks the keys of
// --tls12-destinations as serve does, before it opens the store.
func TestHostRefusesBadTLSKey(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	args := []string{
		"--database", "postgres://db.example/app?sslmode=verify-full",
		"--reason", "lost access", "--tls12-destinations", "*.example:5432", "alice",
	}
	in := hostIO{stdin: strings.NewReader(""), terminal: false, lookup: envOf(nil)}

	err := hostCreateTempAdminWithIO(t.Context(), args, in, &stdout, &stderr)
	if !errors.Is(err, errTLS12Destinations) {
		t.Fatalf("err = %v, want errTLS12Destinations", err)
	}
}

// TestCommandsRefuseAFallbackDatabaseURL sends each URL whose sslmode can
// fall back to plain text to the command check alone, as if the checks of the
// SDK and of the store failed. Remove the check and the case fails.
func TestCommandsRefuseAFallbackDatabaseURL(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, url string
		refused   bool
	}{
		{"no sslmode", "postgres://db.example/app", true},
		{"prefer", "postgres://db.example/app?sslmode=prefer", true},
		{"allow", "postgresql://db.example/app?sslmode=allow", true},
		{"two hosts, prefer", "postgres://one.example,two.example/app?sslmode=prefer", true},
		{"verify-full", "postgres://db.example/app?sslmode=verify-full", false},
		{"require", "postgres://db.example/app?sslmode=require", false},
		{"disable", "postgres://db.example/app?sslmode=disable", false},
		{"socket", "postgres:///app?host=/var/run/postgresql", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for name, check := range map[string]func(string) error{
				"serve": checkDatabaseFlag, "host": checkDatabaseTransport,
			} {
				err := check(tc.url)
				if errors.Is(err, dustpan.ErrStoreTransportFallback) != tc.refused {
					t.Fatalf("%s: refusal = %v, want %v", name, err, tc.refused)
				}

				if tc.refused && !strings.Contains(err.Error(), "sslmode=verify-full") {
					t.Fatalf("%s: the error does not name the fix: %v", name, err)
				}
			}
		})
	}
}

// TestHostRefusesAFallbackDatabaseURL proves that the host command runs the
// check of the sslmode on its --database value.
func TestHostRefusesAFallbackDatabaseURL(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	args := []string{"--database", "postgres://db.example/app?sslmode=prefer", "--reason", "lost access", "alice"}
	in := hostIO{stdin: strings.NewReader(""), terminal: false, lookup: envOf(nil)}

	err := hostCreateTempAdminWithIO(t.Context(), args, in, &stdout, &stderr)
	if !errors.Is(err, dustpan.ErrStoreTransportFallback) {
		t.Fatalf("err = %v, want ErrStoreTransportFallback", err)
	}
}
