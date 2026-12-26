package proxytest_test

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/proxytest"
)

// TestProxyServesItsKeyAndSignsTokens proves that the issuer serves one public
// key, counts the reads, and signs a forged token with another key.
func TestProxyServesItsKeyAndSignsTokens(t *testing.T) {
	t.Parallel()

	now := time.Unix(1_800_000_000, 0)
	p := proxytest.New(t, func() time.Time { return now })

	if good, forged := p.Token(t, "alice"), p.ForgedToken(t, "alice"); good == forged ||
		good[:strings.LastIndex(good, ".")] != forged[:strings.LastIndex(forged, ".")] {
		t.Fatalf("tokens = %q and %q, want the same claims and two signatures", good, forged)
	}

	var transport http.Transport

	transport.TLSClientConfig = new(tls.Config)
	transport.TLSClientConfig.RootCAs = p.RootCAs()
	transport.TLSClientConfig.MinVersion = tls.VersionTLS12
	t.Cleanup(transport.CloseIdleConnections)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, p.KeyURL(), http.NoBody)

	resp, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("read the keys: %v", err)
	}

	body, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err != nil || closeErr != nil {
		t.Fatalf("read the keys: %v, %v", err, closeErr)
	}

	if got := strings.Count(string(body), `"kid"`); got != 1 || p.KeyReads() != 1 {
		t.Fatalf("the JWKS holds %d keys after %d reads, want 1 and 1", got, p.KeyReads())
	}

	if strings.Contains(string(body), `"d"`) {
		t.Fatal("the JWKS holds a private key")
	}
}
