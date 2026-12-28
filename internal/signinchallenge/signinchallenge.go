// Package signinchallenge holds the challenge of a passkey sign-in between its
// start and its end. The start needs no account, so the server stores no
// challenge: it lives in a sealed cookie of the browser, and no caller
// can fill a table with starts.
package signinchallenge

import (
	"context"
	"time"
)

// Cookie is the name of the sealed cookie of the challenge. It is
// SameSite=Strict. It has its own name, so that a sign-in through an identity
// provider in another tab does not replace it.
const Cookie = "__Host-dustpan_passkey"

// Size is the size, in bytes, of a challenge.
const Size = 32

// Records is the provider ID of the records of the used responses in a
// session.TicketStore. The digest of such a record is the SHA-256 of the
// challenge. The colon keeps it apart from each provider:
// session.ValidProviderID refuses it, so no identity provider can have this ID.
const Records = "passkey:sign-in"

// Claims are the fields of the cookie.
type Claims struct {
	// CreatedAt is the time of the start.
	CreatedAt time.Time
	// ExpiresAt is the end of the challenge. The server reads it from the
	// sealed value and never trusts the expiry of the browser.
	ExpiresAt time.Time
	// Kind is the kind of the ceremony.
	Kind string
	// Challenge is the challenge that the response of the passkey must hold.
	Challenge [Size]byte
}

// Sealer seals and opens the cookie with the session key ring. The purpose of
// the seal is the name of the cookie, so no other sealed value opens as a
// challenge and a challenge opens as no other value.
type Sealer interface {
	// SealChallenge returns the value of a cookie with c. It returns
	// session.ErrInvalid for a zero expiry, an empty kind or a zero challenge.
	SealChallenge(ctx context.Context, c Claims) (string, error)
	// OpenChallenge returns the claims of the cookie value raw. It returns
	// session.ErrCookieExpired at or after ExpiresAt, and
	// session.ErrCookieMalformed, session.ErrCookieKeyUnknown or
	// session.ErrCookieOpen for a value that this server did not seal as a
	// challenge.
	OpenChallenge(ctx context.Context, raw string, now time.Time) (Claims, error)
}
