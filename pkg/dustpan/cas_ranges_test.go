package dustpan_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/egress"
)

// casRangeServer starts a server with the public URL and the CAS ranges.
func casRangeServer(t *testing.T, publicURL string, ranges ...netip.Prefix) *dustpan.Server {
	t.Helper()

	st := openAuditStore(t)

	srv, err := dustpan.NewServer(append(auditSinkServerOptions(t, st),
		dustpan.WithPublicURL(publicURL), dustpan.WithCASAllowedRanges(ranges...))...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	return srv
}

// createCAS creates the CAS provider id over the server URL as an administrator.
func createCAS(t *testing.T, srv *dustpan.Server, id, serverURL string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/server/sign-in-providers",
		strings.NewReader(`{"id":"`+id+`","mode":"cas","cas":{"serverURL":"`+serverURL+
			`","subjectAttribute":"employeeNumber"}}`))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	return rec
}

// startStatus returns the status and the target of the start of a sign-in
// through the provider id.
func startStatus(t *testing.T, srv *dustpan.Server, id string) (int, string) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/sign-in/"+id, http.NoBody)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	return rec.Code, rec.Header().Get("Location")
}

// casPublicURL is the public URL of the servers of the tests of the CAS ranges.
const casPublicURL = "https://dustpan.example"

// TestCASServerOnAPrivateAddressIsRefusedByDefault proves that a server with no
// range stores no CAS server on a private address, and that the API shows that
// it has no range.
func TestCASServerOnAPrivateAddressIsRefusedByDefault(t *testing.T) {
	t.Parallel()

	srv := casRangeServer(t, casPublicURL)

	rec := createCAS(t, srv, "campus", "https://10.20.0.5/cas")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "--cas-allowed-ranges") {
		t.Fatalf("create = %d %s, want 400 with the setting that helps", rec.Code, rec.Body.String())
	}

	rec = createCAS(t, srv, "campus", "https://cas.example/cas")
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"allowedRanges":[]`) {
		t.Fatalf("create = %d %s, want 201 with no range", rec.Code, rec.Body.String())
	}
}

// wideCASServer starts a server with wide CAS ranges. The second one holds the
// IPv6 metadata address.
func wideCASServer(t *testing.T) *dustpan.Server {
	t.Helper()

	return casRangeServer(t, casPublicURL, netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00:ec2::/32"))
}

// TestCASAllowedRanges proves that a CAS server inside an allowed range can be
// stored and that a sign-in through it starts, and that the API shows the
// effective ranges.
func TestCASAllowedRanges(t *testing.T) {
	t.Parallel()

	srv := wideCASServer(t)

	for id, serverURL := range map[string]string{
		"campus": "https://10.20.0.5/cas", "campus6": "https://[fd00:ec2::5]/cas",
	} {
		rec := createCAS(t, srv, id, serverURL)
		if rec.Code != http.StatusCreated ||
			!strings.Contains(rec.Body.String(), `"allowedRanges":["10.0.0.0/8","fd00:ec2::/32"]`) {
			t.Fatalf("create = %d %s, want 201 with the effective ranges", rec.Code, rec.Body.String())
		}

		// The start makes the method, and the method checks the address again.
		if code, target := startStatus(t, srv, id); code != http.StatusFound ||
			!strings.HasPrefix(target, serverURL+"/login?") {
			t.Fatalf("start = %d to %q, want 302 to %s", code, target, serverURL)
		}
	}
}

// TestCASAllowedRangesNeverOpenOtherAddresses proves that a wide range opens no
// metadata address, no loopback address and no address outside the range.
func TestCASAllowedRangesNeverOpenOtherAddresses(t *testing.T) {
	t.Parallel()

	srv := wideCASServer(t)

	for name, serverURL := range map[string]string{
		"metadata": "https://169.254.169.254/cas", "metadata IPv6": "https://[fd00:ec2::254]/cas",
		"another range": "https://192.168.1.1/cas", "loopback": "https://127.0.0.1/cas",
		"mapped loopback": "https://[::ffff:127.0.0.1]/cas",
	} {
		if rec := createCAS(t, srv, "campus", serverURL); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: create = %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}
}

// TestNewServerRefusesHostileCASRanges sends a wide or unsafe range straight to
// NewServer, as an embedder does, with no flag parser before it.
func TestNewServerRefusesHostileCASRanges(t *testing.T) {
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
				dustpan.WithCASAllowedRanges(netip.MustParsePrefix(text)))...)
			if !errors.Is(err, egress.ErrRangeTooWide) {
				t.Fatalf("NewServer with the range %s: got %v, want ErrRangeTooWide", text, err)
			}
		})
	}
}

// TestCASProviderNeedsAnHTTPSPublicURL proves that a server with a public URL that
// is not https stores no CAS provider, because no sign-in through it can start.
func TestCASProviderNeedsAnHTTPSPublicURL(t *testing.T) {
	t.Parallel()

	srv := casRangeServer(t, "http://localhost:8080")

	rec := createCAS(t, srv, "campus", "https://cas.example/cas")
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "--public-url") {
		t.Fatalf("create = %d %s, want 400 with the setting that helps", rec.Code, rec.Body.String())
	}
}

// TestCASAllowedRangesOpenNoKeyURL proves that a range of the CAS servers does not
// let a provider of a trusted header read its keys from a private address.
func TestCASAllowedRangesOpenNoKeyURL(t *testing.T) {
	t.Parallel()

	srv := wideCASServer(t)

	req := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		"/api/server/sign-in-providers",
		strings.NewReader(
			`{"id":"iap","mode":"header","header":{"name":"X-Proxy-Jwt","issuer":"https://proxy.example",`+
				`"audience":"dustpan","keyURL":"https://10.20.0.5/jwks.json","trustedProxies":["10.20.0.6"]}}`,
		),
	)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	req.Header.Set("Content-Type", "application/json")

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "the key URL") {
		t.Fatalf("create = %d %s, want 400 for the key URL", rec.Code, rec.Body.String())
	}
}
