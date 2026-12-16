package egresshttp_test

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/internal/egress/egresshttp"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func TestEgressTLSRefusesTLS12ByDefault(t *testing.T) {
	t.Parallel()
	checkTLSRequest(t, tls.VersionTLS12, nil, false, true)
}

func TestEgressTLSNoRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		version           uint16
		key, all, refused bool
	}{
		{"default", tls.VersionTLS12, false, false, true},
		{"modern", tls.VersionTLS13, false, false, false},
		{"exact key", tls.VersionTLS12, true, false, false},
		{"all", tls.VersionTLS12, false, true, false},
		{"floor", tls.VersionTLS11, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var keys []string
			if tc.key {
				keys = []string{receiverKey}
			}
			checkTLSRequest(t, tc.version, keys, tc.all, tc.refused)
		})
	}
}

func TestEgressTLSKeyIsExact(t *testing.T) {
	t.Parallel()
	checkTLSRequest(t, tls.VersionTLS12, []string{"other.example:443", "127.0.0.1:1"}, false, true)
}

const receiverKey = "use the local receiver"

func checkTLSRequest(t *testing.T, version uint16, keys []string, all, refused bool) {
	t.Helper()
	var hellos atomic.Int32
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{
		MinVersion: version,
		MaxVersion: version,
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			hellos.Add(1)
			return srv.TLS, nil
		},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	dest := srv.Listener.Addr().String()
	if len(keys) == 1 && keys[0] == receiverKey {
		keys = []string{dest}
	}
	policy, err := tlspolicy.New(all, keys)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	client := egresshttp.ClientWith(
		loopbackRules(t),
		egress.NoRedirect,
		egress.HTTPSOnly,
		egresshttp.Options{RootCAs: roots, Resolver: nil, TLS: policy},
	)
	t.Cleanup(client.CloseIdleConnections)
	want := version
	if refused {
		want = 0
	}
	checkVersionResponse(t, client, srv, dest, want)
	if hellos.Load() != 1 {
		t.Fatalf("got %d handshakes, want one", hellos.Load())
	}
}

func TestEgressTLSKeyDoesNotOpenRefusedHost(t *testing.T) {
	t.Parallel()
	port, accepts := countingListener(t)
	dest := "rebind.example.test:" + port
	policy, err := tlspolicy.New(false, []string{dest})
	if err != nil {
		t.Fatal(err)
	}
	resolver := fakeResolver(t, []netip.Addr{netip.MustParseAddr("127.0.0.1")})
	client := egresshttp.ClientWith(
		egress.Rules{Allow: nil, LoopbackForTests: false},
		egress.NoRedirect,
		egress.HTTPSOnly,
		egresshttp.Options{RootCAs: nil, Resolver: resolver, TLS: policy},
	)
	t.Cleanup(client.CloseIdleConnections)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+dest, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		t.Fatal("dial was allowed")
	}
	if !errors.Is(err, egresshttp.ErrDialRefused) || accepts.Load() != 0 {
		t.Fatalf("expected dial refusal without a connection, got %v", err)
	}
}

func checkVersionResponse(t *testing.T, client *http.Client, srv *httptest.Server, dest string, want uint16) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		if want == 0 || resp.TLS == nil || resp.TLS.Version != want {
			t.Fatal("unexpected TLS negotiation")
		}
	} else if want != 0 || !errors.Is(err, tlspolicy.ErrVersionRefused) || !strings.Contains(err.Error(), dest) || !strings.Contains(err.Error(), "--tls12-destinations") {
		t.Fatalf("unexpected error: %v", err)
	}
}
