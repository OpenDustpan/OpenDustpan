package s3_test

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/blob/s3"
)

func TestNilClientUsesTLS13(t *testing.T) {
	t.Parallel()
	for _, version := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
		t.Run(tls.VersionName(version), func(t *testing.T) {
			t.Parallel()
			checkNilClientUsesTLS13(t, version)
		})
	}
}

func checkNilClientUsesTLS13(t *testing.T, version uint16) {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{MinVersion: version, MaxVersion: version}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	store, err := s3.New(testSigner(srv.URL, time.Now), "", nil, s3.WithMaxAttempts(1))
	if err != nil {
		t.Fatal(err)
	}
	err = store.Put(t.Context(), mustKey(t, "check"), strings.NewReader("test"))
	if version == tls.VersionTLS13 {
		var verification *tls.CertificateVerificationError
		if !errors.As(err, &verification) {
			t.Fatalf("expected certificate verification after TLS 1.3, got %v", err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), "protocol version") {
		t.Fatalf("want TLS version failure, got %v", err)
	}
}
