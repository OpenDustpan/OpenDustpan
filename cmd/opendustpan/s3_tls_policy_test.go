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
	for _, version := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
		t.Run(tls.VersionName(version), func(t *testing.T) {
			t.Parallel()
			checkS3ClientUsesPolicy(t, version)
		})
	}
}

func checkS3ClientUsesPolicy(t *testing.T, version uint16) {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{MinVersion: version, MaxVersion: version}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	dest := srv.Listener.Addr().String()
	for _, tc := range []struct {
		name  string
		keys  []string
		allow bool
	}{
		{"default", nil, version == tls.VersionTLS13},
		{"other", []string{"other.example:443"}, version == tls.VersionTLS13},
		{"exception", []string{dest}, true},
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
			checkS3Handshake(t, client, srv, version, tc.allow)
		})
	}
}

func checkS3Handshake(t *testing.T, client *http.Client, srv *httptest.Server, version uint16, allow bool) {
	t.Helper()
	dest := srv.Listener.Addr().String()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		if !allow || resp.TLS == nil || resp.TLS.Version != version {
			t.Fatal("unexpected negotiation")
		}
		return
	}
	if allow {
		t.Fatal(err)
	}
	if !errors.Is(err, tlspolicy.ErrVersionRefused) || !strings.Contains(err.Error(), dest) ||
		!strings.Contains(err.Error(), "--tls12-destinations") {
		t.Fatalf("missing TLS refusal: %v", err)
	}
}
