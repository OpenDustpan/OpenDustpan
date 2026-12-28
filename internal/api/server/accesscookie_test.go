package server_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/oauth/oauthtest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/session"
)

// accessCookieOf returns the access cookie that rec sets, or nil.
func accessCookieOf(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == session.AccessCookie && c.Value != "" {
			return c
		}
	}

	return nil
}

// wantAccessCookie fails t unless rec sets the access cookie with the
// attributes of a console cookie and a life of session.AccessLifetime, and with
// the session generation 1 or more. A cookie with no generation proves no fresh
// step to a verdict on a job.
func wantAccessCookie(t *testing.T, h testHandler, what string, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()

	c := accessCookieOf(rec)
	if c == nil {
		t.Fatalf("%s: no access cookie in %v", what, rec.Result().Header)
	}

	if c.Path != "/" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Domain != "" ||
		c.MaxAge != int(session.AccessLifetime/time.Second) {
		t.Fatalf("%s: access cookie = %+v, want Path /, Secure, HttpOnly, Strict, no Domain, 300 seconds", what, c)
	}

	// The zero time opens a cookie of each clock.
	if claims, err := h.jar.sealer.OpenAccess(t.Context(), c.Value, time.Time{}); err != nil || claims.Generation == 0 {
		t.Errorf(
			"%s: access cookie with the generation %d, %v; want the stored generation",
			what,
			claims.Generation,
			err,
		)
	}

	return c
}

// freshDoc is the fresh fact of GET /api/server/session.
type freshDoc struct {
	FreshKind string  `json:"freshKind"`
	FreshAt   *string `json:"freshAt"`
}

// readFresh reads GET /api/server/session with the session cookie and, when
// it is not nil, the access cookie. It returns the answer and the fact.
func readFresh(t *testing.T, h http.Handler, sess, access *http.Cookie) (*httptest.ResponseRecorder, freshDoc) {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/session", http.NoBody)
	req.AddCookie(sess)

	if access != nil {
		req.AddCookie(access)
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/server/session = %d %s, want 200", rec.Code, rec.Body.String())
	}

	var doc freshDoc
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("decode the session %q: %v", rec.Body.String(), err)
	}

	return rec, doc
}

// ssoSignIn signs alice in through the identity provider of e and returns the
// answer of the callback.
func ssoSignIn(t *testing.T, e signInEnv) *httptest.ResponseRecorder {
	t.Helper()

	binding, authURL := e.start(t, "/console/tokens")

	rec := e.callback(t, e.authorize(t, authURL), binding)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("callback = %d, want 303: %s", rec.Code, rec.Body.String())
	}

	return rec
}

// TestSignInSetsAccessCookie proves that the SSO callback sets the access
// cookie next to the session cookie, with the kind sso and the time that the
// provider gave. The tests of the other sign-in routes check their cookie
// with wantAccessCookie: the password of a directory, the local password, the
// passkey, the dev code and the renewal after a password change.
func TestSignInSetsAccessCookie(t *testing.T) {
	t.Parallel()

	e := newSignInEnv(t, true)
	rec := ssoSignIn(t, e)

	sess := cookieOf(rec, "__Host-dustpan_session")
	access := wantAccessCookie(t, e.handler, "SSO callback", rec)

	_, fact := readFresh(t, e.handler, sess, access)
	if fact.FreshKind != string(session.FreshSSO) || fact.FreshAt == nil {
		t.Fatalf("fact = %+v, want the kind sso with a time", fact)
	}

	// The session cookie alone authenticates, with no fact. The embedded
	// handler sends no access cookie of the jar of the test handler.
	if _, none := readFresh(t, e.handler.Handler, sess, nil); none.FreshKind != "" || none.FreshAt != nil {
		t.Fatalf("fact with no access cookie = %+v, want none", none)
	}
}

// TestAccessCookieHandlerHostile proves that a failed sign-in and a request
// with an access token get no access cookie.
func TestAccessCookieHandlerHostile(t *testing.T) {
	t.Parallel()

	e := newSignInEnv(t, true)

	// A callback with no state cookie fails, and sets no cookie.
	_, authURL := e.start(t, "/console/tokens")

	failed := e.callback(t, e.authorize(t, authURL))
	if failed.Code == http.StatusSeeOther || accessCookieOf(failed) != nil {
		t.Fatalf("failed callback = %d with access cookie %v, want no cookie", failed.Code, accessCookieOf(failed))
	}

	// A request with an access token never gets an access cookie.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/session", http.NoBody)
	req.Header.Set("Authorization", "Bearer test-token")

	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)

	if accessCookieOf(rec) != nil {
		t.Fatal("a request with an access token got an access cookie")
	}
}

// TestReissueKeepsFreshAt proves that a request near the expiry of the access
// cookie gets a new cookie with the same fact.
func TestReissueKeepsFreshAt(t *testing.T) {
	t.Parallel()

	e := newSignInEnv(t, true)
	rec := ssoSignIn(t, e)

	sess := cookieOf(rec, "__Host-dustpan_session")
	access := wantAccessCookie(t, e.handler, "SSO callback", rec)

	_, before := readFresh(t, e.handler, sess, access)

	// Far from the expiry: no new cookie.
	if far, _ := readFresh(t, e.handler, sess, access); accessCookieOf(far) != nil {
		t.Fatal("a request far from the expiry got a new access cookie")
	}

	e.clock.Add(session.AccessLifetime - 30*time.Second)

	near, _ := readFresh(t, e.handler, sess, access)
	next := wantAccessCookie(t, e.handler, "re-issue", near)

	e.clock.Add(time.Minute)

	_, after := readFresh(t, e.handler, sess, next)
	if after.FreshKind != before.FreshKind || after.FreshAt == nil || *after.FreshAt != *before.FreshAt {
		t.Fatalf("fact after the re-issue = %+v, want %+v", after, before)
	}
}

// TestReissueOnlyAcceptedCookie proves that a forged, an expired or an
// unbound access cookie gives no fact and no new cookie.
func TestReissueOnlyAcceptedCookie(t *testing.T) {
	t.Parallel()

	e := newSignInEnv(t, true)

	first := ssoSignIn(t, e)
	second := ssoSignIn(t, e)

	sessA := cookieOf(first, "__Host-dustpan_session")
	accessA := wantAccessCookie(t, e.handler, "first sign-in", first)
	accessB := wantAccessCookie(t, e.handler, "second sign-in", second)

	e.clock.Add(session.AccessLifetime - 30*time.Second)

	forged := &http.Cookie{
		Name:     session.AccessCookie,
		Value:    "v1.sk-aaaaaaaaaaaaaaaaaaaa.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		Path:     "/",
		Secure:   true,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}

	for name, c := range map[string]*http.Cookie{"forged": forged, "of another session": accessB} {
		rec, fact := readFresh(t, e.handler, sessA, c)
		if fact.FreshKind != "" || fact.FreshAt != nil || accessCookieOf(rec) != nil {
			t.Fatalf("%s cookie: fact %+v, new cookie %v; want neither", name, fact, accessCookieOf(rec))
		}
	}

	e.clock.Add(time.Minute)

	rec, fact := readFresh(t, e.handler, sessA, accessA)
	if fact.FreshKind != "" || accessCookieOf(rec) != nil {
		t.Fatalf("expired cookie: fact %+v, new cookie %v; want neither", fact, accessCookieOf(rec))
	}
}

// TestSSOAuthTimeHostile proves that an SSO authentication time older than
// the freshness window gives no fact, while the sign-in itself works.
func TestSSOAuthTimeHostile(t *testing.T) {
	t.Parallel()

	e := newSignInEnv(t, true)

	var faults oauthtest.Faults

	faults.AuthTime = e.clock.Now().Add(-session.MaxFreshAuth - time.Minute)
	faults.IgnoreMaxAge = true
	e.idp.SetFaults(faults)

	rec := ssoSignIn(t, e)

	sess, access := cookieOf(rec, "__Host-dustpan_session"), wantAccessCookie(t, e.handler, "old SSO", rec)

	_, fact := readFresh(t, e.handler, sess, access)
	if fact.FreshKind != "" || fact.FreshAt != nil {
		t.Fatalf("fact of an old SSO authentication = %+v, want none", fact)
	}

	// A cookie that belongs to the session and carries no fact never gets a
	// new expiry.
	e.clock.Add(session.AccessLifetime - 30*time.Second)

	if near, _ := readFresh(t, e.handler, sess, access); accessCookieOf(near) != nil {
		t.Fatal("a cookie with no fact got a new access cookie")
	}
}

// TestSSOWithNoAuthTime proves that an SSO sign-in whose provider gives no
// time of the authentication gives no fact: the time of the session is the
// time of the sign-in, not a time that the provider proved.
func TestSSOWithNoAuthTime(t *testing.T) {
	t.Parallel()

	e := newSignInEnv(t, true)

	var faults oauthtest.Faults

	faults.NoAuthTime = true
	e.idp.SetFaults(faults)

	rec := ssoSignIn(t, e)

	_, fact := readFresh(
		t,
		e.handler,
		cookieOf(rec, "__Host-dustpan_session"),
		wantAccessCookie(t, e.handler, "SSO", rec),
	)
	if fact.FreshKind != "" || fact.FreshAt != nil {
		t.Fatalf("fact of an SSO sign-in with no time = %+v, want none", fact)
	}
}

// TestSignInNeedsASealer proves that a handler with a console sign-in and no
// sealer of the access cookie, or of the request cookie, refuses to start.
func TestSignInNeedsASealer(t *testing.T) {
	t.Parallel()

	st := openRouteTestStore(t)

	namespaces, err := namespace.NewService(namespace.Config{Store: st, Now: nil, Installation: "test"})
	if err != nil {
		t.Fatalf("namespace service: %v", err)
	}

	for want, remove := range map[string]func(*apiserver.SignIn){
		"sealer of the access cookie":  func(in *apiserver.SignIn) { in.Sealer = nil },
		"sealer of the request cookie": func(in *apiserver.SignIn) { in.StateSealer = nil },
	} {
		cfg := settingsConfig(t, st, namespaces, allowEach(), nil)
		cfg.SignIn = newStoreSessions(t, st).signIn()
		remove(cfg.SignIn)

		_, err = apiserver.NewHandler(cfg)
		if !errors.Is(err, apiserver.ErrMissingDependency) || !strings.Contains(err.Error(), want) {
			t.Fatalf("NewHandler = %v, want %v for the %s", err, apiserver.ErrMissingDependency, want)
		}
	}
}
