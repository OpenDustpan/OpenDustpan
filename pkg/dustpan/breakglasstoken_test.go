package dustpan_test

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/accesstoken/accesstokentest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

const (
	glassPerson = "prn-glass"
	glassToken  = "tok-glass"
	ownList     = "/api/dustpan/v1/me/tokens"
)

// glassTokenValue returns the value of the token that the account already has.
func glassTokenValue() string { return accesstoken.SecretPrefix + strings.Repeat("A", 43) }

// seedGlass stores a break-glass account, a session of it that started at the
// time at, and a token that the account already had. It returns the secret of
// the session.
func seedGlass(t *testing.T, st *sqlite.Store, at time.Time) session.Secret {
	t.Helper()

	err := st.CreatePrincipal(t.Context(), principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: glassPerson, Subject: "break-glass:ana",
		DisplayName: "Ana", Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
		BreakGlass: true,
	}, storetest.ServerChange(at, principal.Ref(glassPerson)))
	if err != nil {
		t.Fatalf("create the break-glass account: %v", err)
	}

	err = st.CreateToken(t.Context(), accesstoken.Token{
		CreatedAt: at, ExpiresAt: at.Add(24 * time.Hour), LastUsedAt: time.Time{}, RevokedAt: time.Time{},
		DisabledAt: time.Time{}, ID: glassToken, PrincipalID: glassPerson, Name: "old",
		Kind: accesstoken.KindPersonal, ReplacedBy: "", CreatedBy: "restore", MakerID: "",
	}, sha256.Sum256([]byte(glassTokenValue())), storetest.ServerChange(at, accesstoken.TokenRef(glassPerson, glassToken)), accesstokentest.AllowFixture)
	if err != nil {
		t.Fatalf("create the token: %v", err)
	}

	key, err := session.NewSecret()
	if err != nil {
		t.Fatalf("secret: %v", err)
	}

	err = st.CreateSession(t.Context(), session.Session{
		CreatedAt: at, LastSeenAt: at, AuthTime: at, EndedAt: time.Time{}, ID: "ses-glass", PrincipalID: glassPerson,
		Provider: session.LocalProviderID, EndReason: "", SourceIP: "192.0.2.1", UserAgent: "test", Generation: 1,
	}, session.DigestOf(key), storetest.ServerChange(at, "ses-glass"))
	if err != nil {
		t.Fatalf("create the session: %v", err)
	}

	return key
}

// glassServer is a server with one break-glass account, its session and its
// token.
type glassServer struct {
	srv *dustpan.Server
	st  *sqlite.Store
	key session.Secret
}

func newGlassServer(t *testing.T) glassServer {
	t.Helper()

	p := newPorts(t)
	at := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
	key := seedGlass(t, p.st, at)

	opts := append(fullServerOptions(t, p.st, p.blobs, p.authn), signInOptions(t, p.st)...)
	opts = append(opts, dustpan.WithClock(func() time.Time { return at }),
		dustpan.WithSettings(p.st.SettingStore(), cli.SettingDeclarations(), nil))

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	return glassServer{srv: srv, st: p.st, key: key}
}

// withSession sends a request with the session of the account.
func (g glassServer) withSession(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", sessionauth.Cookie+"="+g.key.Reveal())
	req.Header.Set("Origin", "https://dustpan.example")
	req.Header.Set(sessionauth.CSRFHeader, session.CSRFValue(g.key))

	rec := httptest.NewRecorder()
	g.srv.UngatedHandler().ServeHTTP(rec, req)

	return rec
}

// lastEntry returns the last audit entry of the installation.
func (g glassServer) lastEntry(t *testing.T) audit.Entry {
	t.Helper()

	e, ok, err := g.st.LastEntry(t.Context(), audit.ServerScope)
	if err != nil || !ok {
		t.Fatalf("last entry = %t, %v", ok, err)
	}

	return e
}

// awaitEntry returns the last audit entry of the installation when it has the
// action. The server writes the refusal of a token after its answer, so the entry
// can come later than the answer. A missing entry fails the test.
func (g glassServer) awaitEntry(t *testing.T, action string) audit.Entry {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	for {
		e := g.lastEntry(t)
		if e.Action == action {
			return e
		}

		select {
		case <-ctx.Done():
			t.Fatalf("last entry = %+v, want the action %s", e, action)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// TestBreakGlassSessionMakesNoAccessToken checks through the served handler that
// a break-glass session gets no access token, by a create or by a rotation, and
// that it can list and revoke a token that the account already has.
func TestBreakGlassSessionMakesNoAccessToken(t *testing.T) {
	t.Parallel()

	g := newGlassServer(t)

	for _, tc := range []struct{ path, body string }{
		{ownList, `{"name":"escape"}`},
		{ownList + "/" + glassToken + "/rotate", `{}`},
	} {
		rec := g.withSession(t, http.MethodPost, tc.path, tc.body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), errcode.BreakGlassNoToken) ||
			strings.Contains(rec.Body.String(), accesstoken.SecretPrefix) {
			t.Errorf("POST %s = %d %s, want 403 with %s", tc.path, rec.Code, rec.Body, errcode.BreakGlassNoToken)
		}

		if e := g.lastEntry(t); e.Outcome != audit.OutcomeFailure || e.Subject != "break-glass:ana" ||
			e.Reason != errcode.BreakGlassNoToken {
			t.Errorf("POST %s: entry = %+v, want a failure with the reason %s", tc.path, e, errcode.BreakGlassNoToken)
		}
	}

	list := g.withSession(t, http.MethodGet, ownList, "")
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), glassToken) {
		t.Errorf("list = %d %s, want the token", list.Code, list.Body)
	}

	revoke := g.withSession(t, http.MethodDelete, ownList+"/"+glassToken, "")
	if revoke.Code != http.StatusNoContent {
		t.Errorf("revoke = %d %s, want 204", revoke.Code, revoke.Body)
	}
}

// TestBreakGlassTokenAuthenticatesNothing checks through the served handler that
// a token that a break-glass account already has gets 401 on two adapters, and
// that the audit entry has the reason.
func TestBreakGlassTokenAuthenticatesNothing(t *testing.T) {
	t.Parallel()

	g := newGlassServer(t)

	for _, path := range []string{ownList, "/api/user"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody)
		req.Header.Set("Authorization", "Bearer "+glassTokenValue())

		rec := httptest.NewRecorder()
		g.srv.UngatedHandler().ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s with the token = %d %s, want 401", path, rec.Code, rec.Body)
		}
	}

	if e := g.awaitEntry(t, accesstoken.ActionAuthenticate); e.Outcome != audit.OutcomeDenied ||
		e.TokenID != glassToken || e.Reason != string(accesstoken.ReasonBreakGlass) {
		t.Errorf("entry = %+v, want the refusal of %s with the reason %q", e, glassToken, accesstoken.ReasonBreakGlass)
	}
}
