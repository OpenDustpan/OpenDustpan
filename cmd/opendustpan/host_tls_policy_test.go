package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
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

// TestCommandsRefuseAnInsecureDatabaseURL sends each transport to the command
// check alone, as if the checks of the SDK and of the store failed. A mode
// below verify-full needs --allow-insecure-database, and a fallback mode is
// refused also with it. Remove the check and the refused cases fail.
func TestCommandsRefuseAnInsecureDatabaseURL(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, url        string
		refused, allowed bool
	}{
		{"no sslmode", "postgres://db.example/app", true, true},
		{"prefer", "postgres://db.example/app?sslmode=prefer", true, true},
		{"allow", "postgresql://db.example/app?sslmode=allow", true, true},
		{"two hosts, prefer", "postgres://one.example,two.example/app?sslmode=prefer", true, true},
		{"verify-full", "postgres://db.example/app?sslmode=verify-full", false, false},
		{"two hosts, verify-full", "postgres://one.example,two.example/app?sslmode=verify-full", false, false},
		{"verify-ca", "postgres://db.example/app?sslmode=verify-ca", true, false},
		{"require", "postgres://db.example/app?sslmode=require", true, false},
		{"disable", "postgres://db.example/app?sslmode=disable", true, false},
		{"socket", "postgres:///app?host=/var/run/postgresql", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkCommandRule(t, tc.url, map[bool]bool{false: tc.refused, true: tc.allowed})
		})
	}
}

// checkCommandRule runs the check of serve and of the host command on url,
// without and with the setting, and compares the refusal with want.
func checkCommandRule(t *testing.T, url string, want map[bool]bool) {
	t.Helper()

	for name, check := range map[string]func(string, bool) error{
		"serve": checkDatabaseFlag, "host": checkDatabaseTransport,
	} {
		for allow, refused := range want {
			err := check(url, allow)
			if errors.Is(err, cli.ErrDatabaseTransport) != refused {
				t.Fatalf("%s, allow %v: refusal = %v, want %v", name, allow, err, refused)
			}

			if refused && !strings.Contains(err.Error(), "sslmode=verify-full") {
				t.Fatalf("%s: the error does not name the fix: %v", name, err)
			}
		}
	}
}

// TestHostRefusesAnInsecureDatabaseURL proves that the host command runs the
// transport check on its --database value, before it opens a store, and that
// --allow-insecure-database does not allow a fallback mode.
func TestHostRefusesAnInsecureDatabaseURL(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{"--database", "postgres://db.example/app?sslmode=prefer", "--reason", "lost access", "alice"},
		{
			"--database", "postgres://db.example/app?sslmode=prefer", "--allow-insecure-database",
			"--reason", "lost access", "alice",
		},
		{"--database", "postgres://db.example/app?sslmode=disable", "--reason", "lost access", "alice"},
	} {
		var stdout, stderr bytes.Buffer

		in := hostIO{stdin: strings.NewReader(""), terminal: false, lookup: envOf(nil)}

		err := hostCreateTempAdminWithIO(t.Context(), args, in, &stdout, &stderr)
		if !errors.Is(err, cli.ErrDatabaseTransport) {
			t.Fatalf("%v: err = %v, want ErrDatabaseTransport", args, err)
		}
	}
}
