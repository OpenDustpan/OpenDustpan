package dustpan_test

import (
	"database/sql"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

func tokenListOptions(t *testing.T, st *sqlite.Store, seed switchSeed) []dustpan.Option {
	t.Helper()
	if seed == nil {
		return nil
	}
	seed(t, st)
	return []dustpan.Option{dustpan.WithIPAllowlistStore(st)}
}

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

	for _, tc := range []struct {
		name, addr string
		allowed    bool
	}{
		{"inside", "192.0.2.1", true},
		{"outside", "192.0.2.200", false},
		{"mapped inside", "::ffff:192.0.2.1", true},
		{"IPv6 outside", "2001:db8::1", false},
		{"no list", "192.0.2.200", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := tokenRoutes(t, seedSwitchOn)
			dustpan.SeedInstallationList(t, r.store, "192.0.2.0/24,2001:db8::/32")
			setTokenList(t, r, "192.0.2.0/25")
			if tc.name == "no list" {
				checkAllowlistRefusal(t, tokenRequest(t, r, tc.addr, "token", "/api/user"), "token")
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
}

func TestTokenListAdapters(t *testing.T) {
	t.Parallel()
	for _, route := range []struct{ scheme, path string }{
		{"Bearer", "/api/dustpan/v1/me/tokens"},
		{"Bearer", "/api/v2/organizations/acme/entitlement-set"},
		{"Basic", "/tofu/state/acme/main"},
		{"Basic", "/%74ofu/state/acme/main"},
	} {
		t.Run(route.path, func(t *testing.T) {
			t.Parallel()
			r := tokenRoutes(t, seedSwitchOn)
			dustpan.SeedInstallationList(t, r.store, "192.0.2.0/24")
			setTokenList(t, r, "192.0.2.128/25")
			const outside = "192.0.2.1"
			rec := tokenRequest(t, r, outside, route.scheme, route.path)
			checkTokenDenial(t, r, rec, outside, "token")
			requireUnusedToken(t, r, rec)
		})
	}
}

func requireUnusedToken(t *testing.T, r refusalRoutes, rec *httptest.ResponseRecorder) {
	t.Helper()
	tok, err := r.store.GetToken(t.Context(), r.ids["active"])
	if err != nil {
		t.Fatal(err)
	}
	if !tok.LastUsedAt.IsZero() || rec.Header().Get(accesstoken.ExpiryHeader) != "" {
		t.Fatal("unexpected token use or expiry warning")
	}
}

func TestBasicPasswordOutsideBackend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/api/user", http.StatusUnauthorized},
		{"GET", "/api/dustpan/v1/me/tokens", http.StatusUnauthorized},
		{"GET", "/tofu/state/acme/main/extra", http.StatusNotFound},
		{"DELETE", "/tofu/state/acme/main", http.StatusMethodNotAllowed},
		{"GET", "/tofu/state/acme/./main", http.StatusTemporaryRedirect},
		{"GET", "/tofu/state//acme/main", http.StatusTemporaryRedirect},
		{"GET", "/tofu%2fstate/acme/main", http.StatusNotFound},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			t.Parallel()
			r := tokenRoutes(t, seedSwitchOn)
			dustpan.SeedInstallationList(t, r.store, "192.0.2.0/24")
			setTokenList(t, r, "192.0.2.1")
			for _, addr := range []string{"192.0.2.2", "192.0.2.1"} {
				req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, http.NoBody)
				req.RemoteAddr = net.JoinHostPort(addr, "4000")
				req.SetBasicAuth("ci", r.secrets["active"])
				rec := httptest.NewRecorder()
				r.handler.ServeHTTP(rec, req)
				if rec.Code != tc.status {
					t.Fatalf("status = %d, want %d", rec.Code, tc.status)
				}
				requireUnusedToken(t, r, rec)
				if len(denialEntries(t, r.store, "installation", addr)) != 0 {
					t.Fatal("unexpected token denial")
				}
			}
		})
	}
}

func TestAllowedTokenAdapters(t *testing.T) {
	t.Parallel()
	const addr = "192.0.2.1"
	for _, scheme := range []string{"Bearer", "Basic"} {
		t.Run(scheme, func(t *testing.T) {
			t.Parallel()
			r := tokenRoutes(t, seedSwitchOn)
			dustpan.SeedInstallationList(t, r.store, "192.0.2.0/24")
			setTokenList(t, r, addr)
			if scheme == "Bearer" {
				rec := tokenRequest(t, r, addr, scheme, "/api/dustpan/v1/me/tokens")
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, want 200", rec.Code)
				}
				requireTokenUse(t, r, rec, addr)
				return
			}
			seedTokenWorkspace(t, r)
			rec := tokenRequest(t, r, addr, scheme, "/%74ofu/state/acme/main")
			if rec.Code != http.StatusOK || rec.Body.String() != gateState || rec.Header().Get("Content-MD5") == "" {
				t.Fatalf("status = %d, want 200 and the stored state", rec.Code)
			}
			requireTokenUse(t, r, rec, addr)
			checkRevokedBackendGrant(t, r)
		})
	}
}

func requireTokenUse(t *testing.T, r refusalRoutes, rec *httptest.ResponseRecorder, addr string) {
	t.Helper()
	requireNoDenial(t, r.store, addr)
	tok, err := r.store.GetToken(t.Context(), r.ids["active"])
	if err != nil {
		t.Fatal(err)
	}
	want := tok.ExpiresAt.UTC().Format(time.RFC3339)
	if tok.LastUsedAt.IsZero() || rec.Header().Get(accesstoken.ExpiryHeader) != want {
		t.Fatal("missing token use or incorrect expiry warning")
	}
}

func checkRevokedBackendGrant(t *testing.T, r refusalRoutes) {
	t.Helper()
	tok, err := r.store.GetToken(t.Context(), r.ids["active"])
	if err != nil {
		t.Fatal(err)
	}
	fence, entry := storetest.GrantWrite(t, r.store, identity.NamespaceObject("acme"), tok.CreatedAt, "grant:test")
	id := "grt-" + tok.PrincipalID + "-" + access.RoleAdmin
	if revokeErr := r.store.RevokeGrant(t.Context(), id, fence, entry, nil); revokeErr != nil {
		t.Fatal(revokeErr)
	}
	const addr = "192.0.2.1"
	rec := tokenRequest(t, r, addr, "Basic", "/tofu/state/acme/main")
	if rec.Code != http.StatusForbidden || rec.Body.String() != "permission denied\n" ||
		rec.Header().Get("Content-MD5") != "" {
		t.Fatalf("status = %d, want 403 without state", rec.Code)
	}
	entries := denialEntries(t, r.store, "namespace", addr)
	if len(entries) != 1 || entries[0].Action != string(identity.ActionUnitRead) ||
		entries[0].Reason != "denied by policy on GET /tofu/state/{namespace}/{workspace}" ||
		entries[0].TokenID != tok.ID {
		t.Fatal("wrong namespace denial for the revoked grant")
	}
	if len(denialEntries(t, r.store, "installation", addr)) != 0 {
		t.Fatal("unexpected second denial")
	}
}

func seedTokenWorkspace(t *testing.T, r refusalRoutes) {
	t.Helper()
	tok, err := r.store.GetToken(t.Context(), r.ids["active"])
	if err != nil {
		t.Fatal(err)
	}
	ns := namespace.Namespace{
		ID:                  namespace.NewID(),
		CreatedAt:           tok.CreatedAt,
		Name:                "acme",
		PrimaryInstallation: installationName,
		FailoverVersion:     1,
		Overrides:           namespace.Overrides{Forced: false, Unlocked: false},
	}
	if err = r.store.CreateNamespace(t.Context(), ns); err != nil {
		t.Fatal(err)
	}
	seedToolPlacement(t, r.store, ns.Name, "opentofu")
	storePrincipalGrant(t, r.store, tok.PrincipalID, access.RoleAdmin, identity.NamespaceObject(ns.Name))
	const path = "/tofu/state/acme/main"
	for _, op := range []struct{ method, path, body string }{
		{"LOCK", path, `{"ID":"seed"}`},
		{"POST", path + "?ID=seed", gateState},
		{"UNLOCK", path, `{"ID":"seed"}`},
	} {
		req := httptest.NewRequestWithContext(t.Context(), op.method, op.path, strings.NewReader(op.body))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		req.RemoteAddr = "192.0.2.9:4000"
		rec := httptest.NewRecorder()
		r.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("setup %s status = %d", op.method, rec.Code)
		}
	}
}

func checkTokenDenial(t *testing.T, r refusalRoutes, rec *httptest.ResponseRecorder, addr, scope string) {
	t.Helper()
	checkAllowlistRefusal(t, rec, scope)
	if strings.Contains(rec.Body.String(), r.ids["active"]) ||
		strings.Contains(rec.Body.String(), r.secrets["active"]) {
		t.Fatal("the refusal names the token")
	}
	entries := denialEntries(t, r.store, "installation", addr)
	if len(entries) != 1 || entries[0].Object != scope {
		t.Fatal("missing or incorrect denial entry")
	}
	if entries[0].Action != "installation:deny-ip-allowlist" ||
		entries[0].Reason != "the client address is outside an IP allowlist" {
		t.Fatal("wrong denial action or reason")
	}
	if scope == "token" && entries[0].TokenID != r.ids["active"] {
		t.Fatal("missing token ID in the denial entry")
	}
}

func TestTokenListCorruptRow(t *testing.T) {
	t.Parallel()
	r := tokenRoutes(t, seedSwitchOn)
	dustpan.SeedInstallationList(t, r.store, "192.0.2.0/24")
	conn, err := sql.Open("sqlite3", r.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	_, err = conn.ExecContext(
		t.Context(),
		"UPDATE access_tokens SET ip_allowlist = ? WHERE id = ?",
		"invalid",
		r.ids["active"],
	)
	if err != nil {
		t.Fatal(err)
	}
	const addr = "192.0.2.9"
	checkTokenDenial(t, r, tokenRequest(t, r, addr, "token", "/api/user"), addr, "token")
}

func TestTokenListSwitchAndAuthorization(t *testing.T) {
	t.Parallel()
	r := tokenRoutes(t, seedSwitchOn)
	dustpan.SeedInstallationList(t, r.store, "192.0.2.0/24")
	setTokenList(t, r, "192.0.2.1")
	const path = "/api/user"
	const addr = "192.0.2.2"
	checkAllowlistRefusal(t, tokenRequest(t, r, addr, "token", path), "token")
	dustpan.SeedInstallationSetting(t, r.store, ipallow.SettingEnabled, "false")
	if got := tokenRequest(t, r, addr, "token", path).Code; got != http.StatusOK {
		t.Fatalf("switch off: status = %d, want 200", got)
	}
	dustpan.SeedInstallationSetting(t, r.store, ipallow.SettingEnabled, "true")
	checkAllowlistRefusal(t, tokenRequest(t, r, addr, "token", path), "token")
	if got := tokenRequest(t, r, "192.0.2.1", "Bearer", "/api/server/principals").Code; got != http.StatusForbidden {
		t.Fatalf("no grant: status = %d, want 403", got)
	}
	if got := r.serve(t, path, "token", r.secrets["revoked"], 3).Code; got != http.StatusUnauthorized {
		t.Fatalf("revoked: status = %d, want 401", got)
	}
}

func TestMalformedBackendBasic(t *testing.T) {
	t.Parallel()
	r := tokenRoutes(t, seedSwitchOn)
	dustpan.SeedInstallationList(t, r.store, "192.0.2.0/24")
	const addr = "192.0.2.1"
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/tofu/state/acme/main", http.NoBody)
	req.Header.Set("Authorization", "Basic !")
	req.RemoteAddr = net.JoinHostPort(addr, "4000")
	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || rec.Body.String() != "unauthenticated\n" ||
		rec.Header().Get("WWW-Authenticate") != `Basic realm="OpenDustpan"` {
		t.Fatal("wrong response to a malformed Basic credential")
	}
	requireUnusedToken(t, r, rec)
	if len(denialEntries(t, r.store, "installation", addr)) != 0 {
		t.Fatal("unexpected IP denial for a malformed credential")
	}
}

// TestTokenListMappedEntry checks a token list entry written in the
// IPv4-mapped IPv6 form. The entry reads as its one IPv4 address. It admits
// that address in both forms and admits no other address, IPv6 included. The
// raw case stores the mapped text straight in the column, as a row of
// another version could hold it.
func TestTokenListMappedEntry(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		addr string
		want int
	}{
		{"192.0.2.1", http.StatusOK},
		{"::ffff:192.0.2.1", http.StatusOK},
		{"192.0.2.2", http.StatusForbidden},
		{"::ffff:192.0.2.2", http.StatusForbidden},
		{"2001:db8::1", http.StatusForbidden},
		{"2001:db8::c000:201", http.StatusForbidden},
	} {
		for name, write := range map[string]func(*testing.T, refusalRoutes, string){
			"store": setTokenList, "raw": writeRawTokenList,
		} {
			t.Run(fmt.Sprintf("%s %s", tc.addr, name), func(t *testing.T) {
				t.Parallel()
				checkMappedEntry(t, tc.addr, tc.want, write)
			})
		}
	}
}

// checkMappedEntry sets the list ::ffff:192.0.2.1 on the active token with
// write, sends a request from addr and expects the status want.
func checkMappedEntry(t *testing.T, addr string, want int, write func(*testing.T, refusalRoutes, string)) {
	t.Helper()
	r := tokenRoutes(t, seedSwitchOn)
	dustpan.SeedInstallationList(t, r.store, "192.0.2.0/24,2001:db8::/32")
	write(t, r, "::ffff:192.0.2.1")
	rec := tokenRequest(t, r, addr, "token", "/api/user")
	if rec.Code != want {
		t.Fatalf("status = %d, want %d", rec.Code, want)
	}
	if want == http.StatusOK {
		return
	}
	// The audit entry holds the client address in its unmapped form.
	checkTokenDenial(t, r, rec, netip.MustParseAddr(addr).Unmap().String(), "token")
}

// writeRawTokenList writes value straight in the column of the active token.
func writeRawTokenList(t *testing.T, r refusalRoutes, value string) {
	t.Helper()
	conn, err := sql.Open("sqlite3", r.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	_, err = conn.ExecContext(
		t.Context(), "UPDATE access_tokens SET ip_allowlist = ? WHERE id = ?", value, r.ids["active"],
	)
	if err != nil {
		t.Fatal(err)
	}
}
