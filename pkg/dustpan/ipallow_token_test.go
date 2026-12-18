package dustpan_test

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/ipallow"
)

func setTokenList(t *testing.T, r refusalRoutes, value string) {
	t.Helper()
	id := r.ids["active"]
	tok, err := r.store.GetToken(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	list, err := ipallow.DecodeList(value)
	if err != nil {
		t.Fatal(err)
	}
	var e audit.Entry
	e.At, e.Namespace, e.Subject = tok.CreatedAt, audit.ServerScope, "admin"
	e.Action, e.Object = "token:set-ip-allowlist", accesstoken.Ref(id)
	e.Channel, e.Kind, e.Outcome = audit.ChannelAPI, audit.KindChange, audit.OutcomeSuccess
	if err = r.store.SetTokenIPAllowlist(t.Context(), id, list, false, e); err != nil {
		t.Fatal(err)
	}
}

func tokenRequest(t *testing.T, r refusalRoutes, addr, scheme, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
	req.RemoteAddr = net.JoinHostPort(addr, "4000")
	if scheme == "Basic" {
		req.SetBasicAuth("ci", r.secrets["active"])
	} else {
		req.Header.Set("Authorization", scheme+" "+r.secrets["active"])
	}
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	return rec
}

func TestDenyTokenOutsideTokenList(t *testing.T) {
	t.Parallel()
	r := tokenRoutes(t, true)
	dustpan.SeedInstallationList(t, r.store, "192.0.2.0/24,2001:db8::/32")
	setTokenList(t, r, "192.0.2.0/25")
	for _, tc := range []struct {
		name, addr string
		allowed    bool
	}{
		{"inside", "192.0.2.1", true}, {"outside", "192.0.2.200", false},
		{"mapped inside", "::ffff:192.0.2.1", true}, {"IPv6 outside", "2001:db8::1", false},
		{"no list", "192.0.2.200", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "no list" {
				setTokenList(t, r, "")
			}
			rec := tokenRequest(t, r, tc.addr, "token", "/api/user")
			if tc.allowed {
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", rec.Code)
				}
				return
			}
			checkTokenDenial(t, r, rec, tc.addr, "token")
		})
	}
	for _, route := range []struct{ scheme, path string }{
		{"Bearer", "/api/dustpan/v1/me/tokens"}, {"Bearer", "/api/v2/organizations/acme/entitlement-set"}, {"Basic", "/tofu/state/acme/main"},
	} {
		setTokenList(t, r, "192.0.2.128/25")
		checkAllowlistRefusal(t, tokenRequest(t, r, "192.0.2.1", route.scheme, route.path), "token")
	}
}

func checkTokenDenial(t *testing.T, r refusalRoutes, rec *httptest.ResponseRecorder, addr, scope string) {
	t.Helper()
	checkAllowlistRefusal(t, rec, scope)
	if strings.Contains(rec.Body.String(), r.ids["active"]) || strings.Contains(rec.Body.String(), r.secrets["active"]) {
		t.Fatal("the refusal names the token")
	}
	entries := denialEntries(t, r.store, "installation", addr)
	if len(entries) != 1 || entries[0].Object != scope {
		t.Fatal("missing or incorrect denial entry")
	}
	if scope == "token" && entries[0].TokenID != r.ids["active"] {
		t.Fatal("missing token ID in the denial entry")
	}
}
