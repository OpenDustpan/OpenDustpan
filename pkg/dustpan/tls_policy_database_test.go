package dustpan_test

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func TestServerDatabaseUsesPolicy(t *testing.T) {
	t.Parallel()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS12,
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
		{"default", tlspolicy.Policy{}, true}, {"exception", policyOf(t, false, dest), false},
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
