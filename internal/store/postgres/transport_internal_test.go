package postgres

import (
	"crypto/tls"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// TestCheckNoFallbackRefusesEachFallbackMode sends each URL whose sslmode can
// fall back to plain text to the store check alone. Remove the check and the
// refused cases fail.
func TestCheckNoFallbackRefusesEachFallbackMode(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, url, mode string
	}{
		{"no sslmode", "postgres://db.example/app", "prefer"},
		{"prefer", "postgres://db.example/app?sslmode=prefer", "prefer"},
		{"allow", "postgres://db.example/app?sslmode=allow", "allow"},
		{"two hosts", "postgres://one.example,two.example:5433/app?sslmode=prefer", "prefer"},
		{"verify-full", "postgres://db.example/app?sslmode=verify-full", ""},
		{"verify-ca", "postgres://db.example/app?sslmode=verify-ca", ""},
		{"require", "postgres://db.example/app?sslmode=require", ""},
		{"disable", "postgres://db.example/app?sslmode=disable", ""},
		{"socket", "postgres:///app?host=/var/run/postgresql", ""},
		{"two hosts, verify-full", "postgres://one.example,two.example/app?sslmode=verify-full", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := CheckNoFallback(tc.url)
			if tc.mode == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}

				return
			}

			if !errors.Is(err, ErrTransportFallback) {
				t.Fatalf("err = %v, want ErrTransportFallback", err)
			}

			if !strings.Contains(err.Error(), "sslmode "+tc.mode+" for host ") ||
				!strings.Contains(err.Error(), "sslmode=verify-full") {
				t.Fatalf("the error does not name the mode and the fix: %v", err)
			}
		})
	}
}

// TestCheckNoFallbackReadsTheParsedShape gives the check configurations that
// no URL makes: a plain attempt after a TLS attempt for a second host, a
// host name with a control character and no configuration. Each fails closed.
func TestCheckNoFallbackReadsTheParsedShape(t *testing.T) {
	t.Parallel()

	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS13, ServerName: "two.example"}

	parsed, _, err := poolConfig("postgres://one.example/app?sslmode=verify-full")
	if err != nil {
		t.Fatal(err)
	}

	mixed := &parsed.ConnConfig.Config
	mixed.Fallbacks = []*pgconn.FallbackConfig{
		{Host: "two.example", Port: 5432, TLSConfig: tlsConfig},
		nil,
		{Host: "two.example", Port: 5432, TLSConfig: nil},
	}

	err = refuseFallback(mixed)
	if err == nil || !errors.Is(err, ErrTransportFallback) || !strings.Contains(err.Error(), "two.example:5432") {
		t.Fatalf("mixed second host: err = %v", err)
	}

	injectedParsed, _, err := poolConfig("postgres://db.example/app?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}

	injected := &injectedParsed.ConnConfig.Config
	injected.Host = "db.example\nlevel=ERROR"
	injected.Fallbacks = []*pgconn.FallbackConfig{
		{Host: "db.example\nlevel=ERROR", Port: 5432, TLSConfig: tlsConfig},
	}

	err = refuseFallback(injected)
	if err == nil || !errors.Is(err, ErrTransportFallback) || strings.ContainsAny(err.Error(), "\r\n") {
		t.Fatalf("control character: err = %q", err)
	}

	if err := refuseFallback(nil); !errors.Is(err, ErrTransportFallback) {
		t.Fatalf("no configuration: err = %v", err)
	}
}

// errConnectionRefused is an error of the first connection that is not a
// failure on the TLS version.
var errConnectionRefused = errors.New("connection refused")

// versionAlertError is the error text of a peer that refuses the TLS version.
type versionAlertError struct{}

func (versionAlertError) Error() string { return "remote error: tls: protocol version not supported" }

// TestHandshakeErrorNamesTheRightHost proves that a version refusal names
// the host that needs a key, and never names one host of two as the cause.
func TestHandshakeErrorNamesTheRightHost(t *testing.T) {
	t.Parallel()

	cfg, _, err := poolConfig("postgres://one.example,two.example/app?sslmode=verify-full")
	if err != nil {
		t.Fatal(err)
	}

	conn := &cfg.ConnConfig.Config

	firstKeyed, err := tlspolicy.New(false, []string{"one.example:5432"})
	if err != nil {
		t.Fatal(err)
	}

	got := handshakeError(versionAlertError{}, firstKeyed, conn)
	if !errors.Is(got, tlspolicy.ErrVersionRefused) ||
		!strings.Contains(got.Error(), "--tls12-destinations two.example:5432") {
		t.Fatalf("key for the first host: %v", got)
	}

	got = handshakeError(versionAlertError{}, tlspolicy.Policy{}, conn)
	if !errors.Is(got, tlspolicy.ErrVersionRefused) ||
		!strings.Contains(got.Error(), "one.example:5432, two.example:5432") ||
		strings.Contains(got.Error(), "--tls12-destinations one.example") {
		t.Fatalf("no key: %v", got)
	}

	other := errConnectionRefused
	got = handshakeError(other, tlspolicy.Policy{}, conn)
	if !errors.Is(got, other) || errors.Is(got, tlspolicy.ErrVersionRefused) {
		t.Fatalf("other error: %v", got)
	}

	got = handshakeError(versionAlertError{}, tlspolicy.Policy{}, nil)
	if errors.Is(got, tlspolicy.ErrVersionRefused) {
		t.Fatalf("no configuration: %v", got)
	}
}
