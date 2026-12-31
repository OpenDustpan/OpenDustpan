package server_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// stepPasskeys is a passkey service that answers only the passkeys of a
// person: one passkey for each person in held, and err when it is set. Each
// other method panics, so a step check that calls one fails the test.
type stepPasskeys struct {
	apiserver.PasskeyService

	held map[string]bool
	err  error
}

// Passkeys returns one passkey for a person in held.
func (p stepPasskeys) Passkeys(_ context.Context, a mfasvc.Actor) ([]mfa.Passkey, error) {
	if p.err != nil {
		return nil, p.err
	}

	if p.held[a.PrincipalID] {
		return []mfa.Passkey{{
			CreatedAt: time.Time{}, LastUsedAt: time.Time{}, SuspendedAt: time.Time{}, ID: "pky-1",
			PersonID: a.PrincipalID, Name: "laptop", CredentialID: nil, PublicKey: nil, Transports: nil,
			AAGUID: [16]byte{}, SignCount: 0, BackupEligible: false,
		}}, nil
	}

	return nil, nil
}

// errStepPasskeysDown is the error of a passkey service that cannot answer.
var errStepPasskeysDown = errors.New("passkey store is down")

// stepNoSSOFixture is an access fixture with no sign-in provider, and with
// passkeys as its passkey service.
func stepNoSSOFixture(t *testing.T, passkeys apiserver.PasskeyService) accessFixture {
	t.Helper()

	return newAccessFixtureSignIn(t, func(st *sqlite.Store) auditStore { return st }, passkeys,
		func(in *apiserver.SignIn, _ *sqlite.Store) { in.Providers = []apiserver.SignInProvider{} })
}

// stepFixture is an access fixture with the providers "corp" (OIDC), "plain"
// (plain OAuth 2.0) and "proxy" (the trusted header), and with passkeys as its
// passkey service.
func stepFixture(t *testing.T, passkeys apiserver.PasskeyService) accessFixture {
	t.Helper()

	return newAccessFixtureSignIn(t, func(st *sqlite.Store) auditStore { return st }, passkeys,
		func(in *apiserver.SignIn, _ *sqlite.Store) {
			in.Providers = append(corpProviders(),
				apiserver.SignInProvider{
					Method: kindOnlyMethod{kind: session.MethodOAuth}, Header: nil, ID: "plain", DisplayName: "Plain",
					Issuer: "", ClientID: "", Scopes: nil, AutoCreate: false, Stored: false,
				},
				apiserver.SignInProvider{
					Method: kindOnlyMethod{kind: session.MethodHeader}, Header: nil, ID: "proxy", DisplayName: "Proxy",
					Issuer: "", ClientID: "", Scopes: nil, AutoCreate: false, Stored: false,
				})
		})
}

// stepCall is the change that needs a fresh step in the cases: a token of the
// caller.
func stepCall(want int) apiCall {
	return apiCall{method: http.MethodPost, path: "/api/dustpan/v1/me/tokens", body: `{"name":"laptop"}`, want: want}
}

// stepAnswer sends the change of stepCall as the session cookie with the
// access cookie value access ("" sends none), past the jar of the test
// handler, and returns the answer.
func stepAnswer(t *testing.T, f accessFixture, cookie *http.Cookie, csrf, access string) *httptest.ResponseRecorder {
	t.Helper()

	c := stepCall(0)
	req := httptest.NewRequestWithContext(t.Context(), c.method, c.path, strings.NewReader(c.body))
	req.AddCookie(cookie)

	if access != "" {
		req.AddCookie(&http.Cookie{
			Name: session.AccessCookie, Value: access, Secure: true, HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		})
	}

	req.Header.Set(apiserver.CSRFHeader, csrf)
	req.Header.Set("Sec-Fetch-Site", "same-origin")

	rec := httptest.NewRecorder()
	f.handler.Handler.ServeHTTP(rec, req)

	return rec
}

// wantStepRefusal fails t unless rec is 403 with the code of a missing fresh
// step, and with a body that holds text.
func wantStepRefusal(t *testing.T, rec *httptest.ResponseRecorder, text string) {
	t.Helper()

	body := rec.Body.String()
	if rec.Code != http.StatusForbidden || !strings.Contains(body, `"errorCode":"`+errcode.MFAFreshStepRequired+`"`) ||
		!strings.Contains(body, text) {
		t.Fatalf("answer = %d %s, want 403 %s with %q", rec.Code, body, errcode.MFAFreshStepRequired, text)
	}
}

// Texts of the refusals.
const (
	noFactorText = "this person has no factor"
	staleText    = "sign in again"
	passkeyText  = `sign in again with a passkey through POST /api/dustpan/v1/sign-in/passkey/begin before this change",` +
		`"code":403,"errorCode":"mfa.fresh-step-required","reauthenticate":"/api/dustpan/v1/sign-in/passkey/begin"`
)

// TestFreshStepFromTheAccessCookie proves the steps that pass: the fresh fact
// of the access cookie of the session, of a kind that counts for its method.
func TestFreshStepFromTheAccessCookie(t *testing.T) {
	t.Parallel()

	t.Run("a new OIDC sign-in", func(t *testing.T) {
		t.Parallel()

		f := stepFixture(t, nil)
		f.seedSessionAdmin(t, "admin")
		cookie, csrf, _ := f.sessionWith(t, "admin", "corp", f.sessions.Now(), sessionauth.SignInSSO)
		f.asSessionCookie(t, cookie, csrf, stepCall(http.StatusCreated), nil)
	})

	t.Run("a password of a person with no factor and no SSO provider", func(t *testing.T) {
		t.Parallel()

		f := stepNoSSOFixture(t, stepPasskeys{PasskeyService: nil, held: nil, err: nil})
		f.seedSessionAdmin(t, "admin")
		cookie, csrf, _ := f.sessionWith(t, "admin", localuser.ProviderID, f.sessions.Now(),
			sessionauth.SignInPassword)
		f.asSessionCookie(t, cookie, csrf, stepCall(http.StatusCreated), nil)
	})

	t.Run("a passkey of a plain OAuth 2.0 person", func(t *testing.T) {
		t.Parallel()

		f := stepFixture(t, stepPasskeys{PasskeyService: nil, held: map[string]bool{"prn-admin": true}, err: nil})
		f.seedSessionAdmin(t, "admin")
		cookie, csrf, _ := f.sessionWith(t, "admin", "plain", f.sessions.Now(), sessionauth.SignInPasskey)
		f.asSessionCookie(t, cookie, csrf, stepCall(http.StatusCreated), nil)
	})
}

// TestFreshStepFromTheAccessCookieHostile proves that the handler gives no
// step for each fact that must not give one, and the refusal that it gets.
func TestFreshStepFromTheAccessCookieHostile(t *testing.T) {
	t.Parallel()

	withKey := stepPasskeys{PasskeyService: nil, held: map[string]bool{"prn-admin": true}, err: nil}
	noKey := stepPasskeys{PasskeyService: nil, held: nil, err: nil}

	cases := []struct {
		name     string
		fixture  func(t *testing.T, passkeys apiserver.PasskeyService) accessFixture
		passkeys apiserver.PasskeyService
		provider string
		how      sessionauth.SignInMethod
		text     string
	}{
		{
			"a password alone of a person with a factor", stepNoSSOFixture, withKey, localuser.ProviderID,
			sessionauth.SignInPassword, passkeyText,
		},
		{
			"a password alone while an SSO provider exists", stepFixture, noKey, localuser.ProviderID,
			sessionauth.SignInPassword, noFactorText,
		},
		{
			"a plain OAuth 2.0 sign-in with no factor",
			stepFixture,
			noKey,
			"plain",
			sessionauth.SignInNoStep,
			noFactorText,
		},
		{
			"a plain OAuth 2.0 sign-in that claims an SSO time", stepFixture, noKey, "plain", sessionauth.SignInSSO,
			noFactorText,
		},
		{"a plain OAuth 2.0 sign-in with a factor", stepFixture, withKey, "plain", sessionauth.SignInSSO, passkeyText},
		{"a trusted header sign-in", stepFixture, noKey, "proxy", sessionauth.SignInSSO, noFactorText},
		{"a sign-in with no step", stepFixture, noKey, "corp", sessionauth.SignInNoStep, staleText},
		{
			"a provider that the server does not know", stepFixture, withKey, "gone", sessionauth.SignInPasskey,
			"a change needs a console session",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := tc.fixture(t, tc.passkeys)
			f.seedSessionAdmin(t, "admin")
			cookie, csrf, _ := f.sessionWith(t, "admin", tc.provider, f.sessions.Now(), tc.how)
			access, _ := f.handler.jar.get(cookie.Value)

			wantStepRefusal(t, stepAnswer(t, f, cookie, csrf, access), tc.text)
		})
	}
}

// TestFreshStepAccessCookieHostile proves that an access cookie that does not
// belong to the session gives no step: forged, expired, of another person, or
// missing, even when the sign-in of the session is recent. Each subtest makes
// its sessions and cookies after it starts: an access cookie lives
// session.AccessLifetime, and a parallel subtest can wait longer than that
// before it runs.
func TestFreshStepAccessCookieHostile(t *testing.T) {
	t.Parallel()

	f := stepFixture(t, nil)
	f.seedSessionAdmin(t, "admin")

	cases := map[string]func(c accessCookies) string{
		"no access cookie":              func(accessCookies) string { return "" },
		"a forged value":                func(accessCookies) string { return forgedAccessValue },
		"one changed byte":              func(c accessCookies) string { return c.good[:len(c.good)-6] + "AAAAAA" },
		"an expired cookie":             func(c accessCookies) string { return c.expired },
		"the cookie of another person":  func(c accessCookies) string { return c.bobs },
		"the cookie of another session": func(c accessCookies) string { return c.other },
	}

	for name, access := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c := newAccessCookies(t, f)

			wantStepRefusal(t, stepAnswer(t, f, c.cookie, c.csrf, access(c)), staleText)
		})
	}

	t.Run("the good cookie", func(t *testing.T) {
		t.Parallel()

		c := newAccessCookies(t, f)

		if rec := stepAnswer(t, f, c.cookie, c.csrf, c.good); rec.Code != http.StatusCreated {
			t.Fatalf("answer = %d %s, want 201", rec.Code, rec.Body.String())
		}
	})
}

// forgedAccessValue is an access cookie value that no key sealed.
const forgedAccessValue = "v1.sk-aaaaaaaaaaaaaaaaaaaa.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// accessCookies holds a console session of "admin" with a recent SSO sign-in,
// and access cookie values for it: its own good value, an expired value, the
// value of a session of "bob" and the value of another session of "admin".
type accessCookies struct {
	cookie  *http.Cookie
	csrf    string
	good    string
	expired string
	bobs    string
	other   string
}

// newAccessCookies makes the sessions and the access cookie values of
// accessCookies at the time of the call.
func newAccessCookies(t *testing.T, f accessFixture) accessCookies {
	t.Helper()

	cookie, csrf, sess := f.sessionWith(t, "admin", "corp", f.sessions.Now(), sessionauth.SignInSSO)
	good, _ := f.handler.jar.get(cookie.Value)

	bobCookie, _, _ := f.sessionWith(t, "bob", "corp", f.sessions.Now(), sessionauth.SignInSSO)
	bobs, _ := f.handler.jar.get(bobCookie.Value)

	otherCookie, _, _ := f.sessionWith(t, "admin", "corp", f.sessions.Now(), sessionauth.SignInSSO)
	other, _ := f.handler.jar.get(otherCookie.Value)

	// An expired cookie: issued one lifetime and a minute before the start of
	// the session.
	f.handler.sealAt(t, &sess, cookie.Value, sessionauth.SignInSSO,
		sess.CreatedAt.Add(-session.AccessLifetime-time.Minute))
	expired, _ := f.handler.jar.get(cookie.Value)

	return accessCookies{cookie: cookie, csrf: csrf, good: good, expired: expired, bobs: bobs, other: other}
}

// TestFreshStepOfAnAgent proves that the session of an agent never gets a
// step, even with a recent passkey fact. The session checker never gives such
// a session, so the case calls the check of the handler directly.
func TestFreshStepOfAnAgent(t *testing.T) {
	t.Parallel()

	f := stepFixture(t, nil)

	for _, kind := range []principal.Kind{principal.KindAgent, principal.KindService, principal.KindWorkload, ""} {
		var caller sessionauth.Caller

		caller.Match.Session.Provider = "corp"
		caller.Match.Owner.Kind = kind
		caller.Fresh = sessionauth.FreshFact{MFAAt: time.Time{}, At: f.sessions.Now(), Kind: session.FreshPasskey}

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", http.NoBody)

		err := apiserver.CheckSignInFreshnessForTest(f.handler.Handler, req, &caller)
		if err == nil || !strings.Contains(err.Error(), "a change needs a console session") {
			t.Errorf("kind %q: check = %v, want the refusal of a missing step", kind, err)
		}

		caller.Match.Owner.Kind = principal.KindPerson
		if err := apiserver.CheckSignInFreshnessForTest(f.handler.Handler, req, &caller); err != nil {
			t.Errorf("person: check = %v, want nil", err)
		}
	}
}

// TestFreshStepLookupFailsClosed proves that a factor lookup that fails gives
// no step.
func TestFreshStepLookupFailsClosed(t *testing.T) {
	t.Parallel()

	f := stepNoSSOFixture(t, stepPasskeys{PasskeyService: nil, held: nil, err: errStepPasskeysDown})
	f.seedSessionAdmin(t, "admin")

	cookie, csrf, _ := f.sessionWith(t, "admin", localuser.ProviderID, f.sessions.Now(), sessionauth.SignInPassword)
	access, _ := f.handler.jar.get(cookie.Value)

	if rec := stepAnswer(t, f, cookie, csrf, access); rec.Code == http.StatusCreated {
		t.Fatalf("answer = %d %s, want a refusal", rec.Code, rec.Body.String())
	}
}

// TestFreshStepWindowZeroLimitsAPass proves the guard of the handler for a
// window of 0 on its own: a step that passed is stale under a window of 0,
// even if the rule passes it.
func TestFreshStepWindowZeroLimitsAPass(t *testing.T) {
	t.Parallel()

	if got := apiserver.LimitStepForTest(0, sessionauth.StepPassed); got != sessionauth.StepStale {
		t.Errorf("window 0, passed = %d, want StepStale", got)
	}

	if got := apiserver.LimitStepForTest(time.Minute, sessionauth.StepPassed); got != sessionauth.StepPassed {
		t.Errorf("window 1m, passed = %d, want StepPassed", got)
	}

	if got := apiserver.LimitStepForTest(0, sessionauth.StepNoFactor); got != sessionauth.StepNoFactor {
		t.Errorf("window 0, no factor = %d, want StepNoFactor", got)
	}
}
