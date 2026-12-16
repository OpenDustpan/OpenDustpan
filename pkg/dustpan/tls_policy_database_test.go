package dustpan_test

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func TestServerDatabaseUsesPolicy(t *testing.T) {
	t.Parallel()
	for _, version := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
		t.Run(tls.VersionName(version), func(t *testing.T) {
			t.Parallel()
			checkServerDatabaseUsesPolicy(t, version)
		})
	}
}

func checkServerDatabaseUsesPolicy(t *testing.T, version uint16) {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{
		MinVersion: version,
		MaxVersion: version,
		NextProtos: []string{"postgresql"},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	dest := srv.Listener.Addr().String()
	dsn := "postgres://" + dest + "/app?sslmode=verify-full&sslnegotiation=direct"
	for _, tc := range []struct {
		name    string
		policy  tlspolicy.Policy
		refused bool
	}{
		{"default", tlspolicy.Policy{}, version == tls.VersionTLS12}, {"exception", policyOf(t, false, dest), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := append(builtinServerOptions(t), dustpan.WithPostgreSQL(dsn), dustpan.WithTLSPolicy(tc.policy))
			server, err := dustpan.NewServer(opts...)
			if err == nil {
				if closeErr := server.Close(); closeErr != nil {
					t.Error(closeErr)
				}
				t.Fatal("expected database error")
			}
			var verify *tls.CertificateVerificationError
			if !tc.refused && !errors.As(err, &verify) {
				t.Fatalf("expected certificate check after version negotiation, got %v", err)
			}
			if errors.Is(err, tlspolicy.ErrVersionRefused) != tc.refused {
				t.Fatalf("version refusal = %v, want %v", err, tc.refused)
			}
		})
	}
}

// TestOpenStoreRefusesAFallbackTransport proves that the SDK opener refuses
// each sslmode that can fall back to plain text before it calls the store:
// the error comes from the check of OpenStore, not from the store. Remove
// the check and the error text changes.
func TestOpenStoreRefusesAFallbackTransport(t *testing.T) {
	t.Parallel()

	for _, dsn := range []string{
		"postgres://127.0.0.1:1/app",
		"postgres://127.0.0.1:1/app?sslmode=prefer",
		"postgresql://127.0.0.1:1/app?sslmode=allow",
	} {
		st, err := dustpan.OpenStore(t.Context(), dsn)
		if err == nil {
			if closeErr := st.Close(); closeErr != nil {
				t.Error(closeErr)
			}
			t.Fatalf("%s: the store opened", dsn)
		}

		if !errors.Is(err, dustpan.ErrStoreTransportFallback) ||
			!strings.HasPrefix(err.Error(), "check postgres transport: ") {
			t.Fatalf("%s: err = %v, want the refusal of OpenStore", dsn, err)
		}

		if checkErr := dustpan.CheckPostgreSQLTransport(dsn); !errors.Is(checkErr, dustpan.ErrStoreTransportFallback) {
			t.Fatalf("%s: CheckPostgreSQLTransport = %v", dsn, checkErr)
		}
	}

	if err := dustpan.CheckPostgreSQLTransport("postgres://db.example/app?sslmode=verify-full"); err != nil {
		t.Fatalf("verify-full: %v", err)
	}
}
