package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

func TestTransportUsesPolicy(t *testing.T) {
	t.Parallel()
	for _, version := range []uint16{tls.VersionTLS12, tls.VersionTLS13} {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(transportHandler))
		srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, MaxVersion: version}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		dest := srv.Listener.Addr().String()
		for _, keys := range [][]string{nil, {dest}} {
			err := callTLSLauncher(t, srv, keys)
			if version == tls.VersionTLS12 && keys == nil {
				if err == nil || !errors.Is(err, tlspolicy.ErrVersionRefused) || !strings.Contains(err.Error(), dest) ||
					!strings.Contains(err.Error(), "--tls12-destinations") {
					t.Errorf("expected version error for %s, got %v", dest, err)
				}
			} else if err != nil {
				t.Errorf("version %d keys %v: %v", version, keys, err)
			}
		}
	}
}

func callTLSLauncher(t *testing.T, srv *httptest.Server, keys []string) error {
	t.Helper()
	policy, err := tlspolicy.New(false, keys)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := newTransport(srv.URL, policy)
	if err != nil {
		t.Fatal(err)
	}
	transport, ok := tr.client.Transport.(*http.Transport)
	if !ok {
		t.Fatal("expected HTTP transport")
	}
	transport.TLSClientConfig.RootCAs = x509.NewCertPool()
	transport.TLSClientConfig.RootCAs.AddCert(srv.Certificate())
	_, err = tr.Do(
		t.Context(),
		&session.Request{Method: http.MethodPost, Path: "/runner/v1/session/renew", Header: nil, Body: nil},
	)
	return err
}

func TestTransportDefaultPort(t *testing.T) {
	t.Parallel()
	policy, err := tlspolicy.New(false, []string{"dustpan.example:443"})
	if err != nil {
		t.Fatal(err)
	}
	tr, err := newTransport("https://DUSTPAN.example", policy)
	if err != nil {
		t.Fatal(err)
	}
	transport, ok := tr.client.Transport.(*http.Transport)
	if !ok || transport.TLSClientConfig.MinVersion != tls.VersionTLS12 {
		t.Error("expected a match for the default HTTPS port")
	}
}

func TestProxyModeTLSFlags(t *testing.T) {
	t.Parallel()
	base := []string{launcher.Binary, proxyModeName, proxyListenFlag, "127.0.0.1:3128"}
	const key = "registry.example:443"
	opts, err := parseProxyArgv(append(slices.Clone(base), "--tls12-destinations", key))
	if err != nil || opts.policy.MinVersionFor(key) != tls.VersionTLS12 || opts.policy.Listener() != tls.VersionTLS13 {
		t.Fatalf("destination policy: %v", err)
	}
	opts, err = parseProxyArgv(append(slices.Clone(base), "--allow-tls12", "true"))
	if err != nil || opts.policy.Listener() != tls.VersionTLS12 {
		t.Fatalf("listener policy: %v", err)
	}
	for _, pair := range [][]string{
		{"--allow-tls12", "yes"},
		{"--tls12-destinations", "*.example:443"},
		{"--allow-tls12", "false", "--allow-tls12", "true"},
	} {
		if _, err := parseProxyArgv(append(slices.Clone(base), pair...)); !errors.Is(err, launcher.ErrUsage) {
			t.Errorf("want usage for %q, got %v", pair, err)
		}
	}
}
