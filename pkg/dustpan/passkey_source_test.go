package dustpan_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// Targets of the sign-in routes with a WebAuthn credential.
const (
	webauthnBeginRoute  = "/api/dustpan/v1/sign-in/passkey/begin"
	webauthnFinishRoute = "/api/dustpan/v1/sign-in/passkey/finish"
)

// newWebauthnSourceServer returns a server with the sign-in with a WebAuthn
// credential whose trusted proxies are in 10.0.0.0/8, and its store. Its clock
// stands still, so that no budget gets a unit back.
func newWebauthnSourceServer(t *testing.T) (http.Handler, *sqlite.Store) {
	t.Helper()

	st, blobs, authn := requireServerPorts(t)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	opts := append(fullServerOptions(t, st, blobs, authn),
		dustpan.WithPublicURL(localPublicURL),
		dustpan.WithTrustedProxies(netip.MustParsePrefix("10.0.0.0/8")),
		dustpan.WithClock(func() time.Time { return at }),
	)

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	return startedHandler(t, srv), st
}

// webauthnPost sends a POST from the peer remote with the X-Forwarded-For
// value forwarded, which may be empty.
func webauthnPost(t *testing.T, h http.Handler, target, remote, forwarded string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader("{}"))
	req.RemoteAddr = remote
	req.Header.Set("Content-Type", "application/json")

	if forwarded != "" {
		req.Header.Set("X-Forwarded-For", forwarded)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec
}

// errorCodeOf returns the error code of the JSON answer rec, or "".
func errorCodeOf(rec *httptest.ResponseRecorder) string {
	var doc struct {
		ErrorCode string `json:"errorCode"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		return ""
	}

	return doc.ErrorCode
}

// addressUnderAttack is a peer that is not a trusted proxy.
const addressUnderAttack = "198.51.100.7:4000"

// otherClients are clients that have a budget of their own: another peer, and a
// client behind a trusted proxy.
func otherClients() []struct{ name, remote, forwarded string } {
	return []struct{ name, remote, forwarded string }{
		{"another address", "198.51.100.8:4000", "203.0.113.1"},
		{"a client behind a trusted proxy", "10.1.2.3:4000", "192.0.2.77"},
	}
}

// TestWebauthnFailuresUseTheResolvedSourceAddress sends ends with no challenge
// from a peer that is not a trusted proxy, with a new X-Forwarded-For value on
// each request, through the whole server. The budget of the real address refuses
// the peer after 20 failures, whatever the header says: a header from a peer
// that is not trusted is a value that the client chose.
func TestWebauthnFailuresUseTheResolvedSourceAddress(t *testing.T) {
	t.Parallel()

	h, _ := newWebauthnSourceServer(t)

	for i := range 20 {
		rec := webauthnPost(t, h, webauthnFinishRoute, addressUnderAttack, "203.0.113."+strconv.Itoa(i+1))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d: status = %d, want 401: %s", i+1, rec.Code, rec.Body)
		}
	}

	rec := webauthnPost(t, h, webauthnFinishRoute, addressUnderAttack, "203.0.113.200")
	if rec.Code != http.StatusTooManyRequests || errorCodeOf(rec) != errcode.AuthRateLimited {
		t.Fatalf("request over the budget with a new header: status = %d, code %q, want 429 %s: %s",
			rec.Code, errorCodeOf(rec), errcode.AuthRateLimited, rec.Body)
	}

	for _, other := range otherClients() {
		got := webauthnPost(t, h, webauthnFinishRoute, other.remote, other.forwarded)
		if got.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401: %s", other.name, got.Code, got.Body)
		}
	}

	// A spent failure budget refuses no start.
	if got := webauthnPost(t, h, webauthnBeginRoute, addressUnderAttack, ""); got.Code != http.StatusOK {
		t.Errorf("start after the failures: status = %d, want 200: %s", got.Code, got.Body)
	}
}

// slowedAddresses returns the source addresses of the entries of slowed starts.
func slowedAddresses(t *testing.T, st *sqlite.Store) []string {
	t.Helper()

	listing, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list the audit log: %v", err)
	}

	var out []string

	for i := range listing.Entries {
		if strings.Contains(listing.Entries[i].Reason, "start slowed") {
			out = append(out, listing.Entries[i].SourceIP)
		}
	}

	return out
}

// TestWebauthnStartsUseTheResolvedSourceAddress sends starts from a peer that is
// not a trusted proxy, with a new X-Forwarded-For value on each request. After
// 30 starts, the server slows the starts of the real address by 1 second, and
// refuses none. The other clients get their options with no wait.
func TestWebauthnStartsUseTheResolvedSourceAddress(t *testing.T) {
	t.Parallel()

	h, st := newWebauthnSourceServer(t)

	// start reports whether the answer took 1 second at least.
	start := func(what, remote, forwarded string) bool {
		second := time.AfterFunc(time.Second, func() {})

		if rec := webauthnPost(t, h, webauthnBeginRoute, remote, forwarded); rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200: %s", what, rec.Code, rec.Body)
		}

		return !second.Stop()
	}

	for i := range 30 {
		start("start in the budget", addressUnderAttack, "203.0.113."+strconv.Itoa(i+1))
	}

	if got := slowedAddresses(t, st); len(got) != 0 {
		t.Fatalf("slowed starts in the budget = %v, want none", got)
	}

	for range 2 {
		if !start("start over the budget", addressUnderAttack, "203.0.113.200") {
			t.Error("a start over the budget took less than 1 second")
		}
	}

	for _, other := range otherClients() {
		start(other.name, other.remote, other.forwarded)
	}

	if got := slowedAddresses(t, st); !slices.Equal(got, []string{"198.51.100.7"}) {
		t.Errorf("entries of slowed starts = %v, want one of 198.51.100.7", got)
	}
}

// TestUntrustedForwarderIsShown sends requests with a forged X-Forwarded-For
// header from a peer that is not a trusted proxy. The log gets one warning, and
// the settings show the peer. Neither holds the header value, and the trusted
// proxies stay the same.
func TestUntrustedForwarderIsShown(t *testing.T) {
	t.Parallel()

	const forged = "203.0.113.66"

	var logs bytes.Buffer

	h := startedHandler(t, newClientAddrServer(t, &logs, dustpan.WithPublicURL(localPublicURL),
		dustpan.WithTrustedProxies(netip.MustParsePrefix("10.0.0.0/8"))))

	read := func() string {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, settingsPath, http.NoBody)
		req.RemoteAddr = "10.1.2.3:4000"
		req.Header.Set("Authorization", "Bearer "+adminToken)

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("settings: status = %d: %s", rec.Code, rec.Body)
		}

		return rec.Body.String()
	}

	const proxies = `"trustedProxyHeader":"x-forwarded-for","trustedProxies":["10.0.0.0/8"]}`

	if body := read(); !strings.Contains(body, `"clientAddress":{"untrustedForwarder":null,`+proxies) {
		t.Fatalf("settings before the requests = %s, want no forwarder", body)
	}

	for range 3 {
		webauthnPost(t, h, webauthnBeginRoute, addressUnderAttack, forged)
	}

	body := read()
	if !strings.Contains(body, `"peer":"198.51.100.7"},`+proxies) || strings.Contains(body, forged) {
		t.Errorf("settings = %s, want the peer, the same proxies and no header value", body)
	}

	if !strings.Contains(body, `"passkeySignInLimits":{"starts":30,"startRefillSeconds":2,"startDelaySeconds":1,`+
		`"failures":20,"failureWindowSeconds":900,"lookupsAtOnce":8,`) {
		t.Errorf("settings = %s, want the limits of the passkey sign-in", body)
	}

	if text := logs.String(); strings.Count(text, "its peer is not a trusted proxy") != 1 ||
		strings.Contains(text, forged) {
		t.Errorf("log = %s, want one warning and no header value", text)
	}
}
