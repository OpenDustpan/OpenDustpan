package dustpan_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/proxytest"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/egress"
)

// headerKeyRangeServer starts a server with the public URL and the private
// ranges of the trusted-header key URL.
func headerKeyRangeServer(t *testing.T, ranges ...netip.Prefix) *dustpan.Server {
	t.Helper()

	st := openAuditStore(t)

	srv, err := dustpan.NewServer(append(auditSinkServerOptions(t, st),
		dustpan.WithPublicURL(casPublicURL), dustpan.WithHeaderAllowedRanges(ranges...))...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	return srv
}

// createHeader creates the header provider id over the server URL keyURL as an
// administrator.
func createHeader(t *testing.T, srv *dustpan.Server, id, keyURL string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/server/sign-in-providers",
		strings.NewReader(`{"id":"`+id+`","mode":"header","header":{"name":"`+proxytest.Header+
			`","issuer":"`+proxytest.Issuer+`","audience":"`+proxytest.Audience+`","keyURL":"`+keyURL+
			`","trustedProxies":["10.20.0.6"]}}`))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	return rec
}

// TestHeaderOnAPrivateAddressIsRefusedByDefault proves that a server with
// no range stores no trusted-header key URL on a private address, and that the
// answer shows the empty effective ranges.
func TestHeaderOnAPrivateAddressIsRefusedByDefault(t *testing.T) {
	t.Parallel()

	srv := headerKeyRangeServer(t)

	rec := createHeader(t, srv, "iap", "https://10.20.0.5/jwks.json")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "--header-allowed-ranges") ||
		!strings.Contains(rec.Body.String(), "the key URL") {
		t.Fatalf("create = %d %s, want 400 with the setting that helps", rec.Code, rec.Body.String())
	}

	rec = createHeader(t, srv, "iap", "https://proxy.example/jwks.json")
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"allowedRanges":[]`) {
		t.Fatalf("create = %d %s, want 201 with no range", rec.Code, rec.Body.String())
	}
}

// TestHeaderAllowedRanges proves that a trusted-header key URL inside an
// allowed range can be stored, and that the answer shows the effective ranges.
func TestHeaderAllowedRanges(t *testing.T) {
	t.Parallel()

	srv := headerKeyRangeServer(t,
		netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00:ec2::/32"))

	for id, keyURL := range map[string]string{
		"iap": "https://10.20.0.5/jwks.json", "iap6": "https://[fd00:ec2::5]/jwks.json",
	} {
		rec := createHeader(t, srv, id, keyURL)
		if rec.Code != http.StatusCreated ||
			!strings.Contains(rec.Body.String(), `"allowedRanges":["10.0.0.0/8","fd00:ec2::/32"]`) {
			t.Fatalf("create = %d %s, want 201 with the effective ranges", rec.Code, rec.Body.String())
		}
	}
}

// TestHeaderAllowedRangesNeverOpenOtherAddresses proves that a wide range
// opens no metadata address, no loopback address and no address outside it.
func TestHeaderAllowedRangesNeverOpenOtherAddresses(t *testing.T) {
	t.Parallel()

	srv := headerKeyRangeServer(t,
		netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00:ec2::/32"))

	for name, keyURL := range map[string]string{
		"metadata": "https://169.254.169.254/jwks.json", "metadata IPv6": "https://[fd00:ec2::254]/jwks.json",
		"another range": "https://192.168.1.1/jwks.json", "loopback": "https://127.0.0.1/jwks.json",
		"mapped loopback": "https://[::ffff:127.0.0.1]/jwks.json", "link-local": "https://169.254.1.1/jwks.json",
	} {
		if rec := createHeader(t, srv, "iap", keyURL); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: create = %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}
}

// TestHeaderAllowedRangesOpenNoCASURL proves that a range of the trusted
// header key URL does not let a CAS provider reach a private address.
func TestHeaderAllowedRangesOpenNoCASURL(t *testing.T) {
	t.Parallel()

	srv := headerKeyRangeServer(t, netip.MustParsePrefix("10.0.0.0/8"))

	rec := createCAS(t, srv, "campus", "https://10.20.0.5/cas")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "--cas-allowed-ranges") {
		t.Fatalf("create = %d %s, want 400 for the CAS server URL", rec.Code, rec.Body.String())
	}
}

// TestNewServerRefusesHostileHeaderRanges sends a wide or unsafe range
// straight to NewServer, as an embedder does, with no flag parser before it.
func TestNewServerRefusesHostileHeaderRanges(t *testing.T) {
	t.Parallel()

	for _, text := range []string{
		"0.0.0.0/0", "::/0", "::ffff:0:0/96", "127.0.0.0/8", "169.254.0.0/16", "169.254.169.254/32", "fe80::/32",
		"fd00:ec2::254/128", "10.0.0.0/7",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()

			st := openAuditStore(t)

			_, err := dustpan.NewServer(append(auditSinkServerOptions(t, st),
				dustpan.WithPublicURL(casPublicURL),
				dustpan.WithHeaderAllowedRanges(netip.MustParsePrefix(text)))...)
			if !errors.Is(err, egress.ErrRangeTooWide) {
				t.Fatalf("NewServer with the range %s: got %v, want ErrRangeTooWide", text, err)
			}
		})
	}
}
