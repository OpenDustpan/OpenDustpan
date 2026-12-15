package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func TestS3ClientUsesPolicy(t *testing.T) {
	t.Parallel()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	dest := srv.Listener.Addr().String()
	for _, tc := range []struct {
		name  string
		keys  []string
		allow bool
	}{
		{"default", nil, false}, {"other", []string{"other.example:443"}, false}, {"exception", []string{dest}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy, err := tlspolicy.New(false, tc.keys)
			if err != nil {
				t.Fatal(err)
			}
			client := s3HTTPClient(policy)
			if tc.allow {
				roots := x509.NewCertPool()
				roots.AddCert(srv.Certificate())
				client = s3ClientWithRoots(policy, roots)
			}
			t.Cleanup(client.CloseIdleConnections)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err == nil {
				if closeErr := resp.Body.Close(); closeErr != nil {
					t.Error(closeErr)
				}
				if !tc.allow || resp.TLS == nil || resp.TLS.Version != tls.VersionTLS12 {
					t.Fatal("unexpected negotiation")
				}
				return
			}
			if tc.allow {
				t.Fatal(err)
			}
			if !errors.Is(err, tlspolicy.ErrVersionRefused) || !strings.Contains(err.Error(), dest) ||
				!strings.Contains(err.Error(), "--tls12-destinations") {
				t.Fatalf("missing TLS refusal: %v", err)
			}
		})
	}
}
