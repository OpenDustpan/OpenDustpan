package dustpan_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/proxytest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// headerProviderMade is the time at which the provider "iap" was made.
func headerProviderMade() time.Time {
	return time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
}

// headerProviderConfig is the enabled provider "iap" that reads the header of
// proxy from the address 10.0.0.5.
func headerProviderConfig(proxy *proxytest.Proxy) session.ProviderConfig {
	var p session.ProviderConfig

	p.CreatedAt, p.UpdatedAt = headerProviderMade(), headerProviderMade()
	p.ID, p.DisplayName, p.Mode, p.Version = "iap", "IAP", session.ModeHeader, 1
	p.AutoCreate, p.Enabled = true, true
	p.HeaderPreset, p.HeaderName = session.HeaderPresetCustom, proxytest.Header
	p.HeaderIssuer, p.HeaderAudience, p.HeaderKeyURL = proxytest.Issuer, proxytest.Audience, proxy.KeyURL()
	p.HeaderTrustedProxies = []netip.Prefix{netip.MustParsePrefix("10.0.0.5/32")}

	return p
}

// TestTrustedHeaderThroughTheServer proves that the server signs a person in
// with the token of the proxy, and that the removal of the forged headers is in
// front of the routes: a request to the API of a tool with the header of the
// proxy, from another address, writes one audit entry with that address.
func TestTrustedHeaderThroughTheServer(t *testing.T) {
	t.Parallel()

	proxy := proxytest.New(t, time.Now)
	st := openAuditStore(t)

	var entry audit.Entry

	entry.At, entry.Namespace, entry.Subject = headerProviderMade(), audit.ServerScope, "admin"
	entry.Action, entry.Object = "server:manage-sign-in", session.ProviderRef("iap")
	entry.Channel, entry.Kind, entry.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess

	allowReach := func(context.Context, principal.GroupReads, []string, []string) error { return nil }
	if err := st.CreateProviderConfig(t.Context(), headerProviderConfig(proxy), entry, allowReach); err != nil {
		t.Fatalf("create provider: %v", err)
	}

	srv, err := dustpan.NewServer(append(auditSinkServerOptions(t, st),
		dustpan.WithPublicURL("https://dustpan.example"), dustpan.WithSignInLoopbackForTests(proxy.RootCAs()))...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	if err = srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	send := func(conn, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
		req.RemoteAddr = conn
		req.Header.Set(proxytest.Header, proxy.Token(t, "0001"))

		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		return rec
	}

	if rec := send("10.0.0.5:40000", "/api/server/sign-in/iap"); rec.Code != http.StatusSeeOther {
		t.Fatalf("sign-in through the proxy = %d %s, want 303", rec.Code, rec.Body.String())
	}

	send("203.0.113.9:40000", "/api/user")

	list, err := st.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	found := 0

	for i := range list.Entries {
		if strings.HasPrefix(list.Entries[i].Reason, "sign-in.untrusted-proxy") &&
			strings.Contains(list.Entries[i].Reason, "peer 203.0.113.9") {
			found++
		}
	}

	if found != 1 {
		t.Fatalf("a forged header at the Pulumi API wrote %d entries with its address, want 1", found)
	}
}
