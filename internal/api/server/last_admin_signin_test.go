package server_test

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/accesstoken/accesstokentest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/tempadmin"
)

// TestSignInProviderKeepsTheLastAdministrator disables the provider of the one
// site administrator that can sign in, while the password sign-in is on, so
// only the rule of the last administrator refuses it. The answer is a 409 that
// names the next step, with a denied entry, and the provider stays.
func TestSignInProviderKeepsTheLastAdministrator(t *testing.T) {
	t.Parallel()

	const code = "access.last-site-administrator"

	e := newLockoutEnv(t, "beta")
	subject, sess := e.signInSession(t, e.beta, "beta")

	grantAdministrator(t, e, subject)

	rec := e.sendWithSession(
		t, http.MethodPatch, sess, "/api/server/sign-in-providers/beta", `{"version":1,"enabled":false}`,
	)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"`+code+`"`) ||
		!strings.Contains(rec.Body.String(), "break-glass account with a passkey") {
		t.Fatalf("disable = %d %s, want 409 with %s and the next step", rec.Code, rec.Body.String(), code)
	}

	wantDenied(t, e.store, code)

	if !e.betaEnabled(t) {
		t.Fatal("the refused change disabled beta")
	}
}

// recoveryToken makes a temporary administrator and returns the secret of its
// access token.
func recoveryToken(t *testing.T, e lockoutEnv) string {
	t.Helper()

	const id = "prn-temp"

	// The value has the length of a secret, and gives access to nothing.
	secret := accesstoken.SecretPrefix + strings.Repeat("t", accesstoken.SecretLength-len(accesstoken.SecretPrefix))

	at := e.clock.Now()
	p := principal.Principal{
		CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: "temp", DisplayName: "temp",
		Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0, BreakGlass: false,
	}

	if err := e.store.CreatePrincipal(t.Context(), p, storetest.ServerChange(at, principal.Ref(id))); err != nil {
		t.Fatalf("create the person: %v", err)
	}

	record := tempadmin.TempAdmin{
		ExpiresAt: at.Add(time.Hour), CreatedAt: at, EndedAt: time.Time{}, ReviewOpenedAt: time.Time{},
		PrincipalID: id, Subject: "temp", CreatedBy: "@host", Reason: "recovery",
	}
	if err := e.store.CreateTempAdmin(t.Context(), record, storetest.ServerChange(at, tempadmin.Ref(id))); err != nil {
		t.Fatalf("create the record: %v", err)
	}

	tok := accesstoken.Token{
		CreatedAt: at, ExpiresAt: at.Add(time.Hour), LastUsedAt: time.Time{}, RevokedAt: time.Time{},
		DisabledAt: time.Time{}, ID: "tok-temp", PrincipalID: id, Name: "recovery", Kind: accesstoken.KindPersonal,
		ReplacedBy: "", CreatedBy: "@host", MakerID: "",
	}

	err := e.store.CreateToken(
		t.Context(), tok, sha256.Sum256([]byte(secret)),
		storetest.ServerChange(at, accesstoken.Ref(tok.ID)), accesstokentest.AllowFixture,
	)
	if err != nil {
		t.Fatalf("create the token: %v", err)
	}

	grantAdministrator(t, e, "temp")

	return secret
}

// grantAdministrator gives the person of subject the role of a site
// administrator.
func grantAdministrator(t *testing.T, e lockoutEnv, subject string) {
	t.Helper()

	p, err := e.store.GetPrincipalBySubject(t.Context(), subject)
	if err != nil {
		t.Fatalf("read the person: %v", err)
	}

	at := e.clock.Now()
	grant := access.Grant{
		ExpiresAt: nil, CreatedAt: at, Condition: nil, Object: identity.ServerObject(), ID: "grt-" + p.ID,
		Role: access.RoleSiteAdministrator, CreatedBy: "test",
		Subject: access.Subject{Kind: access.SubjectPrincipal, ID: p.ID},
	}
	fence := namespace.Fence{Namespace: "", FailoverVersion: 0}

	if err := e.store.CreateGrant(t.Context(), grant, fence, storetest.ServerChange(at, "@server"), nil); err != nil {
		t.Fatalf("create the grant: %v", err)
	}
}

// TestTemporaryAdministratorDisablesTheLastProvider proves that a temporary
// administrator can disable the provider of the last site administrator with
// its own token, and that the answer and the audit entry say what is left. With
// the fresh step on, the route refuses the token first. A change with another
// field has no exception.
func TestTemporaryAdministratorDisablesTheLastProvider(t *testing.T) {
	t.Parallel()

	e := newLockoutEnv(t, "beta")
	subject, _ := e.signInSession(t, e.beta, "beta")
	grantAdministrator(t, e, subject)

	token := recoveryToken(t, e)

	patch := func(body string) *httptest.ResponseRecorder {
		t.Helper()

		req := httptest.NewRequestWithContext(
			t.Context(), http.MethodPatch, "/api/server/sign-in-providers/beta", strings.NewReader(body),
		)
		req.Header.Set("Authorization", "Bearer "+token)

		rec := httptest.NewRecorder()
		e.handler.ServeHTTP(rec, req)

		return rec
	}

	const disable = `{"version":1,"enabled":false}`

	if rec := patch(disable); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "mfa.fresh-step-required") || !e.betaEnabled(t) {
		t.Fatalf("disable with the fresh step on = %d %s, want 403 and no change", rec.Code, rec.Body.String())
	}

	e.freshOn.Store(false)

	rec := patch(`{"version":1,"enabled":false,"displayName":"Other"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "access.last-site-administrator") ||
		!e.betaEnabled(t) {
		t.Fatalf("disable with another field = %d %s, want 409 and no change", rec.Code, rec.Body.String())
	}

	rec = patch(disable)
	if rec.Code != http.StatusOK || e.betaEnabled(t) ||
		!strings.Contains(rec.Body.String(), "Make a new site administrator before the temporary access ends") {
		t.Fatalf("disable = %d %s, want 200 with the warning", rec.Code, rec.Body.String())
	}

	wantNoAdministratorLeft(t, e)
}

// wantNoAdministratorLeft fails unless the audit log says that the disable of
// the temporary administrator left no site administrator who can sign in.
func wantNoAdministratorLeft(t *testing.T, e lockoutEnv) {
	t.Helper()

	entries := serverEntries(t, e.store)
	if !slices.ContainsFunc(entries, func(en audit.Entry) bool {
		return en.Reason == session.ReasonNoAdministratorLeft && en.Subject == "temp" && en.TokenID == "tok-temp"
	}) {
		t.Fatalf("entries = %+v, want the reason %q", entries, session.ReasonNoAdministratorLeft)
	}
}

// TestUsualDisableHasNoWarning proves that the answer to a disable warns only
// when the disable leaves no site administrator who can sign in.
func TestUsualDisableHasNoWarning(t *testing.T) {
	t.Parallel()

	e := newLockoutEnv(t, "beta")
	_, sess := e.signInSession(t, e.beta, "beta")

	rec := e.sendWithSession(
		t, http.MethodPatch, sess, "/api/server/sign-in-providers/beta", `{"version":1,"enabled":false}`,
	)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "warnings") {
		t.Fatalf("disable = %d %s, want 200 with no warnings", rec.Code, rec.Body.String())
	}
}
