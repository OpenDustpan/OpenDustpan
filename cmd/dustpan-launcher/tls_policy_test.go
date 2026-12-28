package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	// The two transports have the same policy.
	errs := make([]error, 0, 2)
	for i, transport := range []*http.Transport{tr.tr, tr.onceTr} {
		transport.TLSClientConfig.RootCAs = x509.NewCertPool()
		transport.TLSClientConfig.RootCAs.AddCert(srv.Certificate())
		_, err = tr.Do(
			t.Context(),
			&session.Request{
				Method:  http.MethodPost,
				Path:    "/runner/v1/session/renew",
				Header:  nil,
				Body:    nil,
				NewConn: i == 1,
			},
		)
		errs = append(errs, err)
	}
	if (errs[0] == nil) != (errs[1] == nil) {
		t.Errorf("one client refuses and the other one does not: %v", errs)
	}
	return errors.Join(errs...)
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
	if tr.tr.TLSClientConfig.MinVersion != tls.VersionTLS12 {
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

// TestServerKeyDoesNotLowerTheProxy is a regression test: a key for the
// server lowered the minimum of the TLS connection to an HTTPS proxy too. The
// proxy speaks only TLS 1.2 and has no key, so the launcher refuses it with
// the key of the server and without it, and the error names the proxy.
func TestServerKeyDoesNotLowerTheProxy(t *testing.T) {
	t.Parallel()

	proxy := httptest.NewUnstartedServer(http.NotFoundHandler())
	// The proxy speaks only TLS 1.2: the same version as the minimum.
	proxyVersion := uint16(tls.VersionTLS12)
	proxy.TLS = &tls.Config{MinVersion: proxyVersion, MaxVersion: proxyVersion}
	proxy.StartTLS()
	t.Cleanup(proxy.Close)

	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}

	for _, keys := range [][]string{nil, {"server.example:443"}} {
		policy, err := tlspolicy.New(false, keys)
		if err != nil {
			t.Fatal(err)
		}

		tr, err := newTransport("https://server.example", policy)
		if err != nil {
			t.Fatal(err)
		}

		for i, transport := range []*http.Transport{tr.tr, tr.onceTr} {
			transport.Proxy = http.ProxyURL(proxyURL)
			transport.TLSClientConfig.RootCAs = x509.NewCertPool()
			transport.TLSClientConfig.RootCAs.AddCert(proxy.Certificate())
			t.Cleanup(transport.CloseIdleConnections)

			_, err := tr.Do(
				t.Context(),
				&session.Request{
					Method:  http.MethodPost,
					Path:    "/runner/v1/session/renew",
					Header:  nil,
					Body:    nil,
					NewConn: i == 1,
				},
			)
			if !errors.Is(err, tlspolicy.ErrVersionRefused) ||
				!strings.Contains(err.Error(), "--tls12-destinations "+proxyURL.Host) {
				t.Fatalf("keys %v: err = %v, want a version refusal that names the proxy", keys, err)
			}
		}
	}
}

// TestAServerBehindAProxyGetsTheAdvice checks a server that speaks only TLS 1.2
// behind an HTTP proxy. net/http makes that TLS connection and not the TLS dial of
// the launcher. The error names the server and the setting, as with no proxy. A
// server that fails for another reason gets no advice.
//
// Guard under test: namedVersion.
func TestAServerBehindAProxyGetsTheAdvice(t *testing.T) {
	t.Parallel()

	const advice = "TLS handshake with server.example:443: TLS 1.2 is not allowed for this destination: " +
		"set --tls12-destinations server.example:443"

	certs := httptest.NewUnstartedServer(http.NotFoundHandler())
	certs.StartTLS()
	t.Cleanup(certs.Close)

	oldVersion := uint16(tls.VersionTLS12)

	for name, tc := range map[string]struct {
		server *tls.Config
		want   string
	}{
		"only TLS 1.2": {
			&tls.Config{MinVersion: oldVersion, MaxVersion: oldVersion, Certificates: certs.TLS.Certificates}, advice,
		},
		"certificate for another name": {
			&tls.Config{MinVersion: tls.VersionTLS13, Certificates: certs.TLS.Certificates},
			"the certificate of the server is for another name",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			tr, err := newTransport("https://server.example", tlspolicy.Policy{})
			if err != nil {
				t.Fatal(err)
			}

			tr.tr.Proxy = http.ProxyURL(tunnel(t, tc.server))
			tr.tr.TLSClientConfig.RootCAs = x509.NewCertPool()
			tr.tr.TLSClientConfig.RootCAs.AddCert(certs.Certificate())
			t.Cleanup(tr.tr.CloseIdleConnections)

			req := session.Request{
				Method: http.MethodPost, Path: "/runner/v1/session/renew", Header: nil, Body: nil, NewConn: false,
			}
			if _, err = tr.Do(t.Context(), &req); err == nil || err.Error() != tc.want {
				t.Errorf("Do = %v, want %q", err, tc.want)
			}

			_, err = tr.Stream(
				t.Context(),
				&session.StreamRequest{Request: req, Body: nil, Size: 0, Sink: nil, SinkMax: 0},
			)
			if err == nil || err.Error() != tc.want {
				t.Errorf("Stream = %v, want %q", err, tc.want)
			}
		})
	}
}

// tunnel starts an HTTP proxy that answers each CONNECT itself, as a server with
// config. It returns the URL of the proxy.
func tunnel(t *testing.T, config *tls.Config) *url.URL {
	t.Helper()

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("take the connection: %v", err)

			return
		}

		if _, err = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
			t.Errorf("answer the CONNECT: %v", err)
		} else if err = tls.Server(conn, config).HandshakeContext(r.Context()); err == nil {
			t.Error("the handshake succeeded")
		}

		if err = conn.Close(); err != nil {
			t.Errorf("close the connection: %v", err)
		}
	}))
	t.Cleanup(proxy.Close)

	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}

	return u
}
