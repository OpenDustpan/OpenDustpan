package sessionauth_test

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/session"
)

// freshNow is the time of the cases.
func freshNow() time.Time {
	return time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
}

// startedSession returns a stored session that a sign-in started at the time
// of the cases, with the authentication time auth.
func startedSession(auth time.Time) session.Session {
	now := freshNow()

	return session.Session{
		CreatedAt: now, LastSeenAt: now, AuthTime: auth, EndedAt: time.Time{}, ID: "ses-aaaaaaaaaaaaaaaaaaaa",
		PrincipalID: "prn-alice", Provider: "local", EndReason: "", SourceIP: "", UserAgent: "", Generation: 3,
	}
}

func TestClaimsOf(t *testing.T) {
	t.Parallel()

	now := freshNow()

	cases := map[string]struct {
		how     sessionauth.SignInMethod
		auth    time.Time
		kind    session.FreshKind
		freshAt time.Time
		mfaAt   time.Time
	}{
		"passkey": {
			how:     sessionauth.SignInPasskey,
			auth:    now,
			kind:    session.FreshPasskey,
			freshAt: now,
			mfaAt:   now,
		},
		"password and MFA": {
			how:     sessionauth.SignInPasswordMFA,
			auth:    now,
			kind:    session.FreshMFA,
			freshAt: now,
			mfaAt:   now,
		},
		"password alone": {
			how:     sessionauth.SignInPassword,
			auth:    now,
			kind:    session.FreshPassword,
			freshAt: now,
			mfaAt:   time.Time{},
		},
		"SSO with its time": {
			how:     sessionauth.SignInSSO,
			auth:    now.Add(-time.Minute),
			kind:    session.FreshSSO,
			freshAt: now.Add(-time.Minute),
			mfaAt:   time.Time{},
		},
		"dev sign-in": {
			how:     sessionauth.SignInNoStep,
			auth:    now,
			kind:    session.FreshNone,
			freshAt: time.Time{},
			mfaAt:   time.Time{},
		},
		"an unknown method": {
			how:     "totp-of-the-future",
			auth:    now,
			kind:    session.FreshNone,
			freshAt: time.Time{},
			mfaAt:   time.Time{},
		},
		"SSO in the future": {
			how:     sessionauth.SignInSSO,
			auth:    now.Add(time.Second),
			kind:    session.FreshNone,
			freshAt: time.Time{},
			mfaAt:   time.Time{},
		},
		"SSO with no time": {
			how:     sessionauth.SignInSSO,
			auth:    time.Time{},
			kind:    session.FreshNone,
			freshAt: time.Time{},
			mfaAt:   time.Time{},
		},
		"SSO older than 15m": {
			how:     sessionauth.SignInSSO,
			auth:    now.Add(-session.MaxFreshAuth - time.Millisecond),
			kind:    session.FreshNone,
			freshAt: time.Time{},
			mfaAt:   time.Time{},
		},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := startedSession(c.auth)
			got := sessionauth.ClaimsOf(s, c.how, now)

			if got.FreshKind != c.kind || !got.FreshAt.Equal(c.freshAt) || !got.MFAAt.Equal(c.mfaAt) {
				t.Fatalf("ClaimsOf = kind %q at %v, MFA at %v; want %q at %v, MFA at %v",
					got.FreshKind, got.FreshAt, got.MFAAt, c.kind, c.freshAt, c.mfaAt)
			}

			if got.PrincipalID != s.PrincipalID || got.SignInID != s.ID || !got.SignInAt.Equal(s.CreatedAt) {
				t.Fatalf("ClaimsOf does not bind the session: %+v", got)
			}
		})
	}
}

// bound returns access claims of the session s with the method how, issued
// at the time of the cases.
func bound(s session.Session, how sessionauth.SignInMethod) session.AccessClaims {
	now := freshNow()

	return session.AccessClaims{
		Claims: sessionauth.ClaimsOf(s, how, now), IssuedAt: now, ExpiresAt: now.Add(session.AccessLifetime), KeyID: "",
	}
}

// matchOf returns the stored session s as a request finds it.
func matchOf(s session.Session) session.Match {
	var m session.Match

	m.Session = s
	m.Generation = s.Generation

	return m
}

func TestBindFact(t *testing.T) {
	t.Parallel()

	now := freshNow()
	s := startedSession(now)

	got := sessionauth.BindFact(bound(s, sessionauth.SignInPasskey), matchOf(s), now.Add(time.Minute))
	if got.Kind != session.FreshPasskey || !got.At.Equal(now) || !got.MFAAt.Equal(now) {
		t.Fatalf("BindFact = %+v, want the passkey fact of the sign-in", got)
	}

	// Claims with no generation bind to nothing: a renewal keeps the ID of the
	// session, so they would outlive the change of a credential.
	zero := s
	zero.Generation = 0

	if got := sessionauth.BindFact(bound(zero, sessionauth.SignInSSO), matchOf(zero), now); !got.IsZero() {
		t.Fatalf("BindFact with no generation in the claims = %+v, want no fact", got)
	}

	// Each half of the compare of the generation refuses alone.
	next := matchOf(s)
	next.Session.Generation++

	if got := sessionauth.BindFact(bound(s, sessionauth.SignInPasskey), next, now); !got.IsZero() {
		t.Fatalf("BindFact after a renewal of the session = %+v, want no fact", got)
	}

	next = matchOf(s)
	next.Generation++

	if got := sessionauth.BindFact(bound(s, sessionauth.SignInPasskey), next, now); !got.IsZero() {
		t.Fatalf("BindFact after a new generation of the person = %+v, want no fact", got)
	}
}

// TestBindFactHostile sends each mismatch straight to the binding: each one
// gives no fact.
func TestBindFactHostile(t *testing.T) {
	t.Parallel()

	now := freshNow()
	s := startedSession(now)

	cases := map[string]func(c *session.AccessClaims, m *session.Match) time.Time{
		"another person": func(c *session.AccessClaims, _ *session.Match) time.Time {
			c.PrincipalID = "prn-mallory"

			return now
		},
		"another stored session": func(c *session.AccessClaims, _ *session.Match) time.Time {
			c.SignInID = "ses-bbbbbbbbbbbbbbbbbbbb"

			return now
		},
		"no stored session in the claims": func(c *session.AccessClaims, _ *session.Match) time.Time {
			c.SignInID = ""

			return now
		},
		"an older generation": func(_ *session.AccessClaims, m *session.Match) time.Time {
			m.Generation = 4
			m.Session.Generation = 4

			return now
		},
		"another sign-in time": func(c *session.AccessClaims, _ *session.Match) time.Time {
			c.SignInAt = c.SignInAt.Add(time.Millisecond)

			return now
		},
		"an expired cookie": func(c *session.AccessClaims, _ *session.Match) time.Time {
			return c.ExpiresAt
		},
		"a cookie with no expiry": func(c *session.AccessClaims, _ *session.Match) time.Time {
			c.ExpiresAt = time.Time{}

			return now
		},
		"a fresh time in the future": func(c *session.AccessClaims, _ *session.Match) time.Time {
			c.FreshAt = now.Add(time.Minute)

			return now
		},
		"an MFA time in the future": func(c *session.AccessClaims, _ *session.Match) time.Time {
			c.MFAAt = now.Add(time.Minute)

			return now
		},
		"an unknown kind": func(c *session.AccessClaims, _ *session.Match) time.Time {
			c.FreshKind = "root"

			return now
		},
		"a kind with no time": func(c *session.AccessClaims, _ *session.Match) time.Time {
			c.FreshAt = time.Time{}

			return now
		},
	}

	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			c, m := bound(s, sessionauth.SignInPasskey), matchOf(s)
			at := change(&c, &m)

			if got := sessionauth.BindFact(c, m, at); !got.IsZero() {
				t.Fatalf("BindFact = %+v, want no fact", got)
			}
		})
	}

	if got := sessionauth.BindFact(bound(s, sessionauth.SignInNoStep), matchOf(s), now); !got.IsZero() {
		t.Fatalf("BindFact of a renewal = %+v, want no fact", got)
	}
}
