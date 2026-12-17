package oauth

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/tlspolicy"
)

// tls12Server starts an HTTPS server on loopback that speaks only TLS 1.2.
func tls12Server(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()

	// The server speaks only TLS 1.2: the same version as the minimum.
	version := uint16(tls.VersionTLS12)
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{MinVersion: version, MaxVersion: version}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	return srv
}

// outcome is the result that a test case expects from a request.
type outcome string

const (
	// versionRefused is a refusal on the TLS version.
	versionRefused outcome = "refused"
	// versionPassed is a handshake that passes the version check and fails
	// on the certificate after it.
	versionPassed outcome = "passed"
)

func policyOf(t *testing.T, allowAll bool, keys ...string) tlspolicy.Policy {
	t.Helper()

	p, err := tlspolicy.New(allowAll, keys)
	if err != nil {
		t.Fatal(err)
	}

	return p
}

// TestSignInClientsUseThePolicy sends the discovery of an OpenID Connect
// provider and the token request of a plain OAuth provider to a provider
// that speaks only TLS 1.2. The zero policy and a key of another host refuse
// it; the key of the provider and the setting for all connections let the
// version check pass, and the certificate check fails after it.
func TestSignInClientsUseThePolicy(t *testing.T) {
	t.Parallel()

	srv := tls12Server(t, http.NotFoundHandler())
	dest := srv.Listener.Addr().String()

	for _, tc := range []struct {
		name   string
		policy tlspolicy.Policy
		want   outcome
	}{
		{"zero policy", tlspolicy.Policy{}, versionRefused},
		{"key of another host", policyOf(t, false, "idp.example:443"), versionRefused},
		{"key of the provider", policyOf(t, false, dest), versionPassed},
		{"allow all", policyOf(t, true), versionPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := New(t.Context(), Config{
				HTTPClient: nil, TLS: tc.policy, Now: nil, Issuer: srv.URL, ClientID: "dustpan",
				ClientSecret: "not-a-secret", RedirectURL: "https://dustpan.example/callback", Scopes: nil,
			})
			checkRefusal(t, "discovery", err, dest, tc.want)

			err = get(t, safeClient(nil, tc.policy), srv.URL+"/token")
			checkRefusal(t, "token request", err, dest, tc.want)
		})
	}
}

// get sends a GET of target with client and closes the body of an answer.
// It answers the error of the request as the client returns it, so that the
// caller checks its chain.
func get(t *testing.T, client *http.Client, target string) error {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("get %s: %w", target, err)
	}

	closeBody(t, resp)

	return nil
}

func checkRefusal(t *testing.T, step string, err error, dest string, want outcome) {
	t.Helper()

	refused := want == versionRefused

	if err == nil {
		t.Fatalf("%s: a provider with an unknown certificate passed", step)
	}

	if errors.Is(err, tlspolicy.ErrVersionRefused) != refused {
		t.Fatalf("%s: version refusal = %v, want %v", step, err, refused)
	}

	if refused && !strings.Contains(err.Error(), "--tls12-destinations "+dest) {
		t.Fatalf("%s: the error does not name the key: %v", step, err)
	}

	var unknown x509.UnknownAuthorityError
	if !refused && !errors.As(err, &unknown) {
		t.Fatalf("%s: want the certificate check after TLS 1.2, got %v", step, err)
	}
}

func closeBody(t *testing.T, resp *http.Response) {
	t.Helper()

	if err := resp.Body.Close(); err != nil {
		t.Error(err)
	}
}

// TestSafeClientNeverUsesTheDefaultTransport proves that a client with no
// transport gets the policy transport, so a caller that gives a client with
// only a timeout does not get the TLS 1.2 minimum of the default transport.
func TestSafeClientNeverUsesTheDefaultTransport(t *testing.T) {
	t.Parallel()

	srv := tls12Server(t, http.NotFoundHandler())

	for name, base := range map[string]*http.Client{
		"nil client":            nil,
		"client with a timeout": {Timeout: defaultTimeout},
	} {
		err := get(t, safeClient(base, tlspolicy.Policy{}), srv.URL)
		if !errors.Is(err, tlspolicy.ErrVersionRefused) {
			t.Fatalf("%s: err = %v, want a version refusal", name, err)
		}
	}
}

// TestProviderKeyDoesNotLowerTheProxy sends a request to a provider with a
// key through an HTTPS proxy that speaks only TLS 1.2. The key names the
// provider, not the proxy, so the connection to the proxy needs TLS 1.3.
func TestProviderKeyDoesNotLowerTheProxy(t *testing.T) {
	t.Parallel()

	proxy := tls12Server(t, http.NotFoundHandler())
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}

	transport := newPolicyTransport(policyOf(t, false, "idp.example:443"))
	transport.strict.Proxy = http.ProxyURL(proxyURL)
	transport.legacy.Proxy = http.ProxyURL(proxyURL)
	t.Cleanup(transport.CloseIdleConnections)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://idp.example/token", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := transport.RoundTrip(req)
	if err == nil {
		closeBody(t, resp)
		t.Fatal("the request through the proxy passed")
	}

	if !errors.Is(err, tlspolicy.ErrVersionRefused) || !strings.Contains(err.Error(), proxyURL.Host) {
		t.Fatalf("err = %v, want a version refusal that names the proxy", err)
	}
}
