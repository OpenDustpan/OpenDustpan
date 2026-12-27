package sessionauth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/registry/pluginurl"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
)

// clockSessions is fakeSessions with the clock of the cases, which the
// checker reads.
type clockSessions struct {
	*fakeSessions

	now time.Time
}

// Now returns the time of the cases.
func (c clockSessions) Now() time.Time { return c.now }

// freshMatch returns the stored session of the cases, created at now.
func freshMatch(now time.Time) session.Match {
	m := aliceMatch()
	m.Session.CreatedAt = now

	return m
}

// sealedFor seals access claims of the passkey sign-in of the stored session
// m at now with the sealer of h.
func sealedFor(t *testing.T, h sessionkeytest.RingHarness, m session.Match, now time.Time) string {
	t.Helper()

	c := session.AccessClaims{
		Claims: sessionauth.ClaimsOf(m.Session, sessionauth.SignInPasskey, now), IssuedAt: now,
		ExpiresAt: now.Add(session.AccessLifetime), KeyID: "",
	}

	v, err := h.Ring.Sealer().SealAccess(t.Context(), c)
	if err != nil {
		t.Fatalf("SealAccess: %v", err)
	}

	return v
}

// authenticateWith authenticates a GET with the session secret and the
// access cookie value access, with a checker over f and the sealer of h.
func authenticateWith(
	t *testing.T, f *fakeSessions, h sessionkeytest.RingHarness, access string,
) (sessionauth.Caller, error) {
	t.Helper()

	c, err := sessionauth.New(clockSessions{fakeSessions: f, now: h.Clock.Now()}, []string{consoleOrigin},
		sessionauth.WithSealer(h.Ring.Sealer()))
	if err != nil {
		t.Fatalf("new checker: %v", err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/session", http.NoBody)
	req.AddCookie(&http.Cookie{
		Name: sessionauth.Cookie, Value: newSecret(t).Reveal(), Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})

	if access != "" {
		req.AddCookie(&http.Cookie{
			Name: sessionauth.AccessCookie, Value: access, Path: "/", Secure: true, HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		})
	}

	_, caller, err := c.Authenticate(req)

	return caller, err
}

// TestCallerFreshHostile sends each hostile access cookie straight to the
// cookie check: each one gives no fact, and the request still authenticates
// when its stored session does.
func TestCallerFreshHostile(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	now := h.Clock.Now()
	m := freshMatch(now)

	good := sealedFor(t, h, m, now)

	refresh, err := h.Ring.Sealer().SealRefresh(t.Context(), session.RefreshClaims{
		Claims: sessionauth.ClaimsOf(m.Session, sessionauth.SignInPasskey, now), KeyID: "",
	})
	if err != nil {
		t.Fatalf("SealRefresh: %v", err)
	}

	other := freshMatch(now)
	other.Session.ID = "ses-2"
	other.Session.PrincipalID = "prn-2"

	cases := map[string]string{
		"a forged value":             "v1.sk-aaaaaaaaaaaaaaaaaaaa.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"a value of another kind":    refresh,
		"a cookie of another person": sealedFor(t, h, other, now),
		"one changed byte":           good[:len(good)-6] + "AAAAAA",
	}

	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			caller, err := authenticateWith(
				t,
				&fakeSessions{err: nil, match: m, entry: noEntry(), signOut: false, calls: 0},
				h,
				value,
			)
			if err != nil {
				t.Fatalf("Authenticate = %v, want the stored session to authenticate", err)
			}

			if !caller.Fresh.IsZero() || caller.Access != nil {
				t.Fatalf("caller = %+v, want no fact and no claims", caller.Fresh)
			}
		})
	}

	t.Run("a cookie with no stored session", func(t *testing.T) {
		t.Parallel()

		_, err := authenticateWith(
			t,
			&fakeSessions{err: session.ErrUnauthenticated, match: m, entry: noEntry(), signOut: false, calls: 0},
			h,
			good,
		)
		if err == nil {
			t.Fatal("Authenticate with no stored session = nil, want an error")
		}
	})

	t.Run("the cookie of the session", func(t *testing.T) {
		t.Parallel()

		caller, err := authenticateWith(
			t,
			&fakeSessions{err: nil, match: m, entry: noEntry(), signOut: false, calls: 0},
			h,
			good,
		)
		if err != nil || caller.Fresh.Kind != session.FreshPasskey {
			t.Fatalf("Authenticate = %+v, %v; want the passkey fact", caller.Fresh, err)
		}
	})
}

// errSealer is a sealer whose OpenAccess returns the claims of a bound
// cookie together with an error, as a sealer of another version could.
type errSealer struct {
	session.Sealer

	claims session.AccessClaims
}

// OpenAccess returns the claims and ErrCookieExpired.
func (s errSealer) OpenAccess(_ context.Context, _ string, _ time.Time) (session.AccessClaims, error) {
	return s.claims, session.ErrCookieExpired
}

// TestCallerFreshOpenError proves that a sealer that returns claims with an
// error gives no fact: the checker does not use the claims of a failed open.
func TestCallerFreshOpenError(t *testing.T) {
	t.Parallel()

	now := time.UnixMilli(time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC).UnixMilli()).UTC()
	m := freshMatch(now)
	claims := session.AccessClaims{
		Claims: sessionauth.ClaimsOf(m.Session, sessionauth.SignInPasskey, now), IssuedAt: now,
		ExpiresAt: now.Add(session.AccessLifetime), KeyID: "",
	}

	c, err := sessionauth.New(
		clockSessions{
			fakeSessions: &fakeSessions{err: nil, match: m, entry: noEntry(), signOut: false, calls: 0},
			now:          now,
		},
		[]string{consoleOrigin},
		sessionauth.WithSealer(errSealer{Sealer: nil, claims: claims}),
	)
	if err != nil {
		t.Fatalf("new checker: %v", err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/server/session", http.NoBody)
	req.AddCookie(&http.Cookie{
		Name: sessionauth.Cookie, Value: newSecret(t).Reveal(), Path: "/", Secure: true, HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	req.AddCookie(&http.Cookie{
		Name: sessionauth.AccessCookie, Value: "v1.sk-aaaaaaaaaaaaaaaaaaaa.AAAA", Path: "/", Secure: true,
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})

	_, caller, err := c.Authenticate(req)
	if err != nil {
		t.Fatalf("Authenticate = %v, want the stored session to authenticate", err)
	}

	if !caller.Fresh.IsZero() || caller.Access != nil {
		t.Fatalf("caller = %+v, want no fact and no claims after a failed open", caller.Fresh)
	}
}

// TestSessionAuth_URLTokenIsNotACookie sends a signed plugin URL token of the
// same session key ring as each cookie. As the session cookie it authenticates
// nothing and reads no session. As the access cookie it gives no fact.
func TestSessionAuth_URLTokenIsNotACookie(t *testing.T) {
	t.Parallel()

	h := sessionkeytest.NewRingHarness(t)
	now := h.Clock.Now()

	signer, err := pluginurl.NewSigner(h.Ring.PurposeKeys(), h.Clock.Now)
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}

	claims, err := pluginurl.NewClaims("ns-abcdefghij0123456789", "acme", "payments", "1.0.0",
		pluginurl.Issuer{PrincipalID: "prn-alice", Subject: "corp:alice", Kind: identity.KindPerson, Admin: true})
	if err != nil {
		t.Fatalf("NewClaims: %v", err)
	}

	u, err := signer.Sign(t.Context(), claims)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	f := &fakeSessions{err: nil, match: freshMatch(now), entry: noEntry(), signOut: false, calls: 0}

	_, _, err = newChecker(t, f).Authenticate(request(t, http.MethodGet, u.Token, nil))
	if !errors.Is(err, identity.ErrUnauthenticated) || f.calls != 0 {
		t.Fatalf(
			"a URL token as the session cookie = %v after %d reads, want ErrUnauthenticated and none",
			err,
			f.calls,
		)
	}

	caller, err := authenticateWith(t, f, h, u.Token)
	if err != nil || !caller.Fresh.IsZero() || caller.Access != nil {
		t.Fatalf("a URL token as the access cookie = %+v, %v; want no fact", caller.Fresh, err)
	}
}
