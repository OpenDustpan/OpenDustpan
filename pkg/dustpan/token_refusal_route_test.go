package dustpan_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// refusalClock is a settable clock of the route tests of refused tokens.
type refusalClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *refusalClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.now
}

func (c *refusalClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.now = c.now.Add(d)
}

// refusalRoutes is a server with one token for each ended state.
type refusalRoutes struct {
	handler http.Handler
	store   *sqlite.Store
	path    string
	// secrets maps the name of a case to the raw token.
	secrets map[string]string
	// ids maps the name of a case to the ID of its token.
	ids map[string]string
}

// newRefusalRoutes builds the full server and makes a revoked, an expired and a
// disabled token, and an active one.
func newRefusalRoutes(t *testing.T) refusalRoutes {
	t.Helper()
	return tokenRoutes(t, nil)
}

func tokenRoutes(t *testing.T, seed switchSeed) refusalRoutes {
	t.Helper()

	path := filepath.Join(t.TempDir(), "dustpan.db")
	st, blobs, authn := serverPortsAt(t, path)

	start := tokenFixtureStart(t, st, seed)
	clock := &refusalClock{mu: sync.Mutex{}, now: start}

	tokens, err := accesstoken.NewService(accesstoken.Config{
		Makers: nil,
		Store:  st, Principals: st, Audit: st, TempAdmins: nil, Guard: noFreshStepGuard(t), Authorizer: nil,
		Reach: access.ReachConfig{
			Grants: nil, Roles: nil, Callers: nil, Principals: nil, Collections: nil, Units: nil, Now: clock.Now,
			Settings: access.FixedSettings(true),
		},
		Logger: nil, Now: clock.Now, NewID: nil,
	})
	if err != nil {
		t.Fatalf("token service: %v", err)
	}

	principals, err := principal.NewService(principal.Config{
		TempAdmins: nil, Store: st, Guard: principal.AdminOnlyGuard{}, Namespaces: nil, Tokens: nil,
		GroupReach: nil, Now: clock.Now, NewID: nil,
	})
	if err != nil {
		t.Fatalf("principal service: %v", err)
	}

	root := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: "admin", DisplayName: "admin",
		Admin: true, TokenID: "", TokenExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}
	entry := audit.Entry{
		At: clock.Now(), Namespace: "", Subject: "admin", IDPSubject: "", TokenID: "",
		Action: string(identity.ActionServerManageTokens), Object: "", Version: "", ValuePath: "",
		ValueCount: nil, SourceIP: "192.0.2.1", UserAgent: "test", Channel: audit.ChannelAPI, Kind: "",
		Outcome: "", RequestID: "", PrevHash: "", Hash: "", Sequence: 0, Changes: nil, ObjectID: "",
		FenceVersion: 0, Reason: "", PrincipalKind: "", JobID: "", Origin: nil,
	}

	r := refusalRoutes{
		handler: nil, store: st, path: path, secrets: map[string]string{
			"unknown": accesstoken.SecretPrefix + strings.Repeat("A", 43),
		}, ids: map[string]string{"unknown": ""},
	}

	// The token that the sweep disables belongs to a service principal: the
	// sweep also disables an idle person.
	ci, err := principals.CreatePrincipal(t.Context(), entry,
		principal.Input{Subject: "ci-idle", DisplayName: "", Kind: principal.KindService})
	if err != nil {
		t.Fatalf("create service principal: %v", err)
	}

	idle, idleSecret, err := tokens.Create(t.Context(), root, entry, accesstoken.ScopeService, accesstoken.Input{
		ExpiresAt: clock.Now().Add(200 * 24 * time.Hour), PrincipalID: ci.ID, Name: "idle",
	})
	if err != nil {
		t.Fatalf("create idle token: %v", err)
	}

	r.secrets["disabled"], r.ids["disabled"] = idleSecret.Reveal(), idle.ID

	clock.Advance(accesstoken.DefaultInactivity + time.Hour)

	if _, sweepErr := tokens.SweepInactive(t.Context(), entry); sweepErr != nil {
		t.Fatalf("sweep: %v", sweepErr)
	}

	alice, err := principals.CreatePrincipal(t.Context(), entry,
		principal.Input{Subject: "alice@example.com", DisplayName: "", Kind: principal.KindPerson})
	if err != nil {
		t.Fatalf("create person: %v", err)
	}

	own := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Subject: alice.Subject,
		DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{}, Kind: identity.KindPerson,
		Credential: identity.CredentialAccessToken, JobID: "",
	}

	for name, life := range map[string]time.Duration{
		"revoked": 30 * 24 * time.Hour, "expired": time.Hour, "active": accesstoken.ExpiryWarningImminent,
	} {
		tok, secret, createErr := tokens.Create(t.Context(), own, entry, accesstoken.ScopeOwn, accesstoken.Input{
			ExpiresAt: clock.Now().Add(life), PrincipalID: alice.ID, Name: name,
		})
		if createErr != nil {
			t.Fatalf("create %s token: %v", name, createErr)
		}

		r.secrets[name], r.ids[name] = secret.Reveal(), tok.ID
	}

	if revokeErr := tokens.Revoke(t.Context(), own, entry, accesstoken.ScopeOwn, r.ids["revoked"]); revokeErr != nil {
		t.Fatalf("revoke: %v", revokeErr)
	}

	clock.Advance(2 * time.Hour)

	opts := append(fullServerOptions(t, st, blobs, authn), dustpan.WithClock(clock.Now))
	opts = append(opts, tokenListOptions(t, st, seed)...)
	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	r.handler = startedHandler(t, srv)

	return r
}

// serve sends a request with the bearer value from the source address of the
// number n.
func (r refusalRoutes) serve(t *testing.T, path, scheme, raw string, n int) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
	req.Header.Set("Authorization", scheme+" "+raw)
	req.RemoteAddr = fmt.Sprintf("192.0.2.%d:4000", n)

	rec := httptest.NewRecorder()
	r.handler.ServeHTTP(rec, req)

	return rec
}

// endedRoutes returns the route families of the ended token tests.
func endedRoutes() []struct{ name, path, scheme string } {
	return []struct{ name, path, scheme string }{
		{"pulumi", "/api/user", "token"},
		{"tfe", "/api/v2/organizations/acme/entitlement-set", "Bearer"},
		{"neutral", "/api/dustpan/v1/me/tokens", "Bearer"},
	}
}

// TestEndedTokenAnswersTheSame401 proves that an expired, a revoked and a
// disabled token get the same status, headers and body as an unknown token on
// each route family.
func TestEndedTokenAnswersTheSame401(t *testing.T) {
	t.Parallel()

	r := newRefusalRoutes(t)
	n := 10

	for _, route := range endedRoutes() {
		n++
		want := r.serve(t, route.path, route.scheme, r.secrets["unknown"], n)

		if want.Code != http.StatusUnauthorized {
			t.Fatalf("%s: unknown token = %d %s, want 401", route.name, want.Code, want.Body)
		}

		for _, name := range []string{"expired", "revoked", "disabled"} {
			n++
			requireSameAnswer(t, route.name+" "+name, r.serve(t, route.path, route.scheme, r.secrets[name], n), want)
		}
	}
}

// requireSameAnswer checks that got has the status, the body and the headers
// of want. The request ID and the date differ for each request.
func requireSameAnswer(t *testing.T, label string, got, want *httptest.ResponseRecorder) {
	t.Helper()

	if got.Code != want.Code || got.Body.String() != want.Body.String() {
		t.Errorf("%s: %d %q, want %d %q", label, got.Code, got.Body, want.Code, want.Body)
	}

	for key, values := range want.Header() {
		if key == "X-Request-Id" || key == "Date" {
			continue
		}

		if strings.Join(got.Header()[key], ",") != strings.Join(values, ",") {
			t.Errorf("%s: header %s = %v, want %v", label, key, got.Header()[key], values)
		}
	}

	if len(got.Header()) != len(want.Header()) {
		t.Errorf("%s: headers %v, want %v", label, got.Header(), want.Header())
	}
}

// TestEndedTokenWritesAuditEntry proves that an expired token over a real
// route writes one entry with the reason and the token ID, and an unknown
// token one entry with no token ID.
func TestEndedTokenWritesAuditEntry(t *testing.T) {
	t.Parallel()

	r := newRefusalRoutes(t)

	for _, tc := range []struct {
		name, reason, subject string
	}{
		{"expired", "expired", "token:" + r.ids["expired"]},
		{"unknown", "unknown token", "token:unknown"},
	} {
		before := r.refusalEntries(t)

		rec := r.serve(t, "/api/dustpan/v1/me/tokens", "Bearer", r.secrets[tc.name], 77)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s = %d, want 401", tc.name, rec.Code)
		}

		after := r.entriesAfter(t, len(before))
		if len(after) != len(before)+1 {
			t.Fatalf("%s: %d entries, want %d", tc.name, len(after), len(before)+1)
		}

		e := after[0]
		if e.Reason != tc.reason || e.TokenID != r.ids[tc.name] || e.Subject != tc.subject ||
			e.Outcome != audit.OutcomeDenied || e.SourceIP != "192.0.2.77" || e.RequestID == "" ||
			strings.Contains(fmt.Sprintf("%+v", e), r.secrets[tc.name]) {
			t.Errorf("%s: entry = %+v", tc.name, e)
		}
	}
}

// entriesAfter lists the entries when there are more than before, or after five
// seconds. The server writes the entry of a refusal after the answer.
func (r refusalRoutes) entriesAfter(t *testing.T, before int) []audit.Entry {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)

	for {
		entries := r.refusalEntries(t)
		if len(entries) > before || time.Now().After(deadline) {
			return entries
		}

		time.Sleep(5 * time.Millisecond)
	}
}

// refusalEntries lists the entries of refused tokens in the server scope,
// newest first.
func (r refusalRoutes) refusalEntries(t *testing.T) []audit.Entry {
	t.Helper()

	list, err := r.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	var out []audit.Entry

	for i := range list.Entries {
		if list.Entries[i].Action == accesstoken.ActionAuthenticate {
			out = append(out, list.Entries[i])
		}
	}

	return out
}

// The address tests need a fixed credential lifetime. Only the inactivity
// tests need to put their idle token before the database clock.
func tokenFixtureStart(t *testing.T, st *sqlite.Store, seed switchSeed) time.Time {
	t.Helper()
	if seed != nil {
		return time.Date(2026, time.October, 14, 12, 0, 0, 0, time.UTC).Add(-accesstoken.DefaultInactivity - time.Hour)
	}
	// The sweep reads the clock of the database, so the tokens start one
	// inactivity period and one hour before the time of the database.
	dbNow, err := st.DatabaseNow(t.Context())
	if err != nil {
		t.Fatalf("database now: %v", err)
	}

	return dbNow.UTC().Truncate(time.Millisecond).Add(-accesstoken.DefaultInactivity - time.Hour)
}
