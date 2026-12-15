package s3_test

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/blob/s3"
)

func TestNilClientUsesTLS13(t *testing.T) {
	t.Parallel()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	store, err := s3.New(testSigner(srv.URL, time.Now), "", nil, s3.WithMaxAttempts(1))
	if err != nil {
		t.Fatal(err)
	}
	err = store.Put(t.Context(), mustKey(t, "check"), strings.NewReader("test"))
	if err == nil || !strings.Contains(err.Error(), "protocol version") {
		t.Fatalf("want TLS version failure, got %v", err)
	}
}
