package sessionauth

import (
	"time"

	"opendustpan.org/opendustpan/pkg/session"
)

// The fresh fact of a console session. The stored session answers who the
// person is. The access cookie answers how and when the person last gave a
// fresh authentication. Only a sign-in writes the fact, and a request never
// moves it.

// FreshFact is the fresh authentication that a request carries: its kind,
// its time and the time of the last MFA step. The zero FreshFact is no fact.
type FreshFact struct {
	MFAAt time.Time
	At    time.Time
	Kind  session.FreshKind
}

// IsZero reports whether f is no fact.
func (f FreshFact) IsZero() bool {
	return f.Kind == session.FreshNone && f.At.IsZero() && f.MFAAt.IsZero()
}

// SignInMethod names how a sign-in authenticated the person, for the fresh
// fact of its access cookie.
type SignInMethod string

// Methods of a sign-in.
const (
	// SignInPasskey is a passkey with user verification.
	SignInPasskey SignInMethod = "passkey"
	// SignInPasswordMFA is a password and a second factor.
	SignInPasswordMFA SignInMethod = "password-mfa"
	// SignInPassword is a password alone, at the installation or at a
	// directory.
	SignInPassword SignInMethod = "password"
	// SignInSSO is an authentication at the SSO identity provider that gave
	// its time. The time is the AuthTime of the session.
	SignInSSO SignInMethod = "sso"
	// SignInNoStep is a start of a session with no step of this sign-in: a
	// dev sign-in, an SSO sign-in whose provider gave no time, or the
	// renewal of a session after a change of a credential.
	SignInNoStep SignInMethod = "none"
)

// ClaimsOf builds the claims of an access cookie from the stored session s
// that a sign-in started at now, and from the method of the sign-in. It sets
// a kind and a time only for a step that happened in this sign-in. An SSO
// time that is zero, after now, or older than MaxFreshAuth gives no
// fact. An unknown method gives no fact.
func ClaimsOf(s session.Session, how SignInMethod, now time.Time) session.Claims {
	c := session.Claims{
		SignInAt: wireMilli(s.CreatedAt), AuthTime: wireMilli(s.AuthTime), MFAAt: time.Time{},
		FreshAt: time.Time{}, IdleDeadline: time.Time{}, AbsoluteDeadline: time.Time{}, PrincipalID: s.PrincipalID,
		SignInID: s.ID, Provider: s.Provider, FreshKind: session.FreshNone, Restriction: session.RestrictionNone,
		Generation: s.Generation, RefreshKey: session.Thumbprint{}, CSRF: session.CSRF{},
	}

	now = wireMilli(now)

	switch how {
	case SignInPasskey:
		c.FreshKind, c.FreshAt, c.MFAAt = session.FreshPasskey, now, now
	case SignInPasswordMFA:
		c.FreshKind, c.FreshAt, c.MFAAt = session.FreshMFA, now, now
	case SignInPassword:
		c.FreshKind, c.FreshAt = session.FreshPassword, now
	case SignInSSO:
		at := wireMilli(s.AuthTime)
		if !at.IsZero() && !at.After(now) && now.Sub(at) <= session.MaxFreshAuth {
			c.FreshKind, c.FreshAt = session.FreshSSO, at
		}
	case SignInNoStep:
		// A start with no step of this sign-in gives no fact.
	default:
		// An unknown method gives no fact.
		c.FreshKind = session.FreshNone
	}

	return c
}

// BindFact returns the fact of the access claims c when c belongs to the
// stored session m at now: the same stored session ID (in SignInID), the
// same principal, the same sign-in time, the same generation, an expiry after
// now, and a fact that is complete. Claims with no generation bind to no
// session. It returns the
// zero FreshFact otherwise. The stored session authenticates only while its
// generation is the stored one, so a bump ends the fact with the session.
func BindFact(c session.AccessClaims, m session.Match, now time.Time) FreshFact {
	var none FreshFact

	if !boundTo(&c, &m, now) || !completeFact(&c, now) {
		return none
	}

	return FreshFact{MFAAt: c.MFAAt, At: c.FreshAt, Kind: c.FreshKind}
}

// boundTo reports whether the claims c belong to the stored session m and
// have not expired at now.
func boundTo(c *session.AccessClaims, m *session.Match, now time.Time) bool {
	switch {
	case c.PrincipalID == "" || c.PrincipalID != m.Session.PrincipalID:
		return false
	case c.SignInID == "" || c.SignInID != m.Session.ID:
		return false
	case c.Generation == 0 || c.Generation != m.Session.Generation || c.Generation != m.Generation:
		// A renewal keeps the ID of the session, so the generation is what
		// ends the fact of the cookie from before the change.
		return false
	case c.SignInAt.IsZero() || !c.SignInAt.Equal(wireMilli(m.Session.CreatedAt)):
		return false
	default:
		return liveAt(c, now)
	}
}

// liveAt reports whether the claims c have not expired at now.
func liveAt(c *session.AccessClaims, now time.Time) bool {
	// Defense in depth: OpenAccess refuses an expired cookie. This check
	// stays, so that a caller with claims from another source cannot use
	// them after the expiry, and it does not rely on the sealer.
	return !c.ExpiresAt.IsZero() && now.Before(c.ExpiresAt)
}

// completeFact reports whether the claims c hold a known kind with a time
// that is not after now.
func completeFact(c *session.AccessClaims, now time.Time) bool {
	// An unknown kind from a value of another version gives no fact.
	known := c.FreshKind == session.FreshPasskey || c.FreshKind == session.FreshMFA ||
		c.FreshKind == session.FreshPassword ||
		c.FreshKind == session.FreshSSO
	if !known {
		return false
	}

	return !c.FreshAt.IsZero() && !c.FreshAt.After(now) && !c.MFAAt.After(now)
}

// wireMilli returns t at a whole millisecond in UTC, as a sealed value keeps
// it, or the zero time.
func wireMilli(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}

	return time.UnixMilli(t.UnixMilli()).UTC()
}
