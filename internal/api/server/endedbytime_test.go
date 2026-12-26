package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// personOfSignIn returns the principal that signIn signs in.
func (e signInEnv) personOfSignIn(t *testing.T) principal.Principal {
	t.Helper()

	p, err := e.store.GetPrincipalBySubject(t.Context(), "corp:"+alice().Subject)
	if err != nil {
		t.Fatalf("principal of the sign-in: %v", err)
	}

	return p
}

// refusedAnswer is the body of a 401 and its error code.
type refusedAnswer struct{ body, code string }

// refusedSession reads the session with the cookies, and returns the 401.
func (e signInEnv) refusedSession(t *testing.T, cookies ...*http.Cookie) refusedAnswer {
	t.Helper()

	rec := e.get(t, "/api/server/session", cookies...)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("session = %d %s, want 401", rec.Code, rec.Body.String())
	}

	var body struct {
		ErrorCode string `json:"errorCode"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the refusal: %v", err)
	}

	return refusedAnswer{body: rec.Body.String(), code: body.ErrorCode}
}

// TestASessionThatEndedByTimeSaysSo proves that the 401 names the end by time for
// the idle limit and for the maximum length.
func TestASessionThatEndedByTimeSaysSo(t *testing.T) {
	t.Parallel()

	const step = 10 * time.Minute

	idle := newSignInEnv(t, true)
	cookie := idle.signIn(t)
	idle.clock.Add(session.DefaultIdle)

	if code := idle.refusedSession(t, cookie).code; code != errcode.SessionEndedByTime {
		t.Errorf("code after the idle limit = %q, want %q", code, errcode.SessionEndedByTime)
	}

	long := newSignInEnv(t, true)
	cookie = long.signIn(t)

	for elapsed := step; elapsed < session.DefaultMaxLength; elapsed += step {
		long.clock.Add(step)

		if code, _ := long.readSession(t, cookie); code != http.StatusOK {
			t.Fatalf("session after %s = %d, want 200", elapsed, code)
		}
	}

	long.clock.Add(step)

	if code := long.refusedSession(t, cookie).code; code != errcode.SessionEndedByTime {
		t.Errorf("code after the maximum length = %q, want %q", code, errcode.SessionEndedByTime)
	}
}

// TestOtherEndsKeepThePlainRefusal proves that each other cause gives one same body
// with the plain code, also for a session that is past its time too.
func TestOtherEndsKeepThePlainRefusal(t *testing.T) {
	t.Parallel()

	noSession := newSignInEnv(t, true)

	plain := noSession.refusedSession(t)
	if plain.code != errcode.AuthUnauthenticated {
		t.Fatalf("code with no cookie = %q, want %q", plain.code, errcode.AuthUnauthenticated)
	}

	unknown, err := session.NewSecret()
	if err != nil {
		t.Fatalf("new secret: %v", err)
	}

	for _, tc := range []struct {
		// end ends the session of cookie, and returns the value that the
		// browser sends then.
		end  func(t *testing.T, e signInEnv, cookie *http.Cookie) string
		name string
	}{
		{name: "damaged cookie", end: func(_ *testing.T, _ signInEnv, c *http.Cookie) string {
			return c.Value[1:]
		}},
		// A restore of a backup from before the sign-in gives this case too.
		{name: "unknown session", end: func(*testing.T, signInEnv, *http.Cookie) string {
			return unknown.Reveal()
		}},
		{name: "sign-out", end: signOutOf},
		{name: "revoked session", end: func(t *testing.T, e signInEnv, c *http.Cookie) string {
			t.Helper()

			entry := policyChangeEntry(e.clock.Now())

			_, err := e.store.BumpGeneration(t.Context(), e.personOfSignIn(t).ID, session.BumpPassword, 0, entry)
			if err != nil {
				t.Fatalf("revoke the sessions: %v", err)
			}

			return c.Value
		}},
		{name: "disabled person", end: func(t *testing.T, e signInEnv, c *http.Cookie) string {
			t.Helper()

			entry := policyChangeEntry(e.clock.Now())
			if err := e.store.DisablePrincipal(t.Context(), e.personOfSignIn(t).ID, entry); err != nil {
				t.Fatalf("disable the person: %v", err)
			}

			return c.Value
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newSignInEnv(t, true)
			cookie := &http.Cookie{
				Name:     apiserver.SessionCookie,
				Value:    tc.end(t, e, e.signIn(t)),
				Path:     "/",
				Secure:   true,
				HttpOnly: true,
				SameSite: http.SameSiteStrictMode,
			}

			if got := e.refusedSession(t, cookie); got != plain {
				t.Errorf("answer = %s, want %s", got, plain)
			}

			e.clock.Add(session.DefaultMaxLength)

			if got := e.refusedSession(t, cookie); got != plain {
				t.Errorf("answer past the time = %s, want %s", got, plain)
			}
		})
	}
}

// signOutOf signs the session of cookie out through the route, and returns the value
// of the cookie.
func signOutOf(t *testing.T, e signInEnv, cookie *http.Cookie) string {
	t.Helper()

	_, body := e.readSession(t, cookie)

	if code := e.signOut(t, cookie, body.CSRFToken); code != http.StatusNoContent {
		t.Fatalf("sign-out = %d, want 204", code)
	}

	return cookie.Value
}

// signOut posts the sign-out of the session of cookie.
func (e signInEnv) signOut(t *testing.T, cookie *http.Cookie, csrf string) int {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/server/sign-out", http.NoBody)
	req.AddCookie(cookie)
	req.Header.Set(apiserver.CSRFHeader, csrf)
	req.Header.Set("Origin", consoleOrigin)

	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)

	return rec.Code
}
