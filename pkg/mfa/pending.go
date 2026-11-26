package mfa

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
)

// Limits of the values of a pending sign-in.
const (
	// PendingIDPrefix is the prefix of the ID of a pending sign-in.
	PendingIDPrefix = "psi-"
	// MaxPendingSourceIPBytes is the most bytes of the source address of a
	// pending sign-in.
	MaxPendingSourceIPBytes = 128
	// MaxPendingUserAgentBytes is the most bytes of the user agent of a
	// pending sign-in.
	MaxPendingUserAgentBytes = 512
)

// ValidFirstMethod reports whether m is a first method of the allowlist.
func ValidFirstMethod(m FirstMethod) bool {
	return m == FirstPassword || m == FirstLDAP
}

// Validate returns ErrInvalid for a new pending sign-in that a store must not
// hold: an ID without the prefix, an empty person, a first method that is not
// on the allowlist, a source address or a user agent that is too long, is not
// UTF-8 or holds a control character, a failure count other than 0, a zero
// time, an expiry that is not after the creation, or a lifetime above
// PendingLifetime. The source address and the user agent go to the audit log,
// so they hold no line break. On ErrInvalid the adapter rolls back its
// transaction and has no caller identity, so the calling service writes the
// denial audit entry in its own write. The change mfa writes that entry and
// tests it in TestSecondFactorDenialIsAudited
// (internal/mfasvc/second_factor_denial_test.go).
func (p Pending) Validate() error {
	if !strings.HasPrefix(p.ID, PendingIDPrefix) {
		return fmt.Errorf("%w: pending sign-in ID has no prefix %q", ErrInvalid, PendingIDPrefix)
	}

	if err := validID("pending sign-in ID", p.ID); err != nil {
		return err
	}

	if err := validID("person ID", p.PersonID); err != nil {
		return err
	}

	if !ValidFirstMethod(p.Method) {
		return fmt.Errorf("%w: first method %s is not on the allowlist", ErrInvalid, ident.Echo(string(p.Method)))
	}

	if err := validText("source address", p.SourceIP, MaxPendingSourceIPBytes); err != nil {
		return err
	}

	if err := validText("user agent", p.UserAgent, MaxPendingUserAgentBytes); err != nil {
		return err
	}

	return p.validateTimes()
}

// validateTimes returns ErrInvalid for the failure count and the times of a
// new pending sign-in that a store must not hold.
func (p Pending) validateTimes() error {
	switch {
	case p.Failures != 0:
		return fmt.Errorf("%w: a new pending sign-in has no failure", ErrInvalid)
	case p.CreatedAt.IsZero() || p.FirstAt.IsZero():
		return fmt.Errorf("%w: pending sign-in has no creation time or no first-method time", ErrInvalid)
	case !p.ExpiresAt.After(p.CreatedAt):
		return fmt.Errorf("%w: pending sign-in expiry is not after its creation", ErrInvalid)
	case p.ExpiresAt.Sub(p.CreatedAt) > PendingLifetime:
		return fmt.Errorf("%w: pending sign-in lifetime is above %s", ErrInvalid, PendingLifetime)
	default:
		return nil
	}
}

// validText returns ErrInvalid unless s is valid UTF-8 of at most limit bytes
// with no control character and no hidden character.
func validText(field, s string, limit int) error {
	if len(s) > limit || !utf8.ValidString(s) || ident.HasHidden(s) {
		return fmt.Errorf("%w: %s is not UTF-8 text of at most %d bytes with no control character", ErrInvalid, field,
			limit)
	}

	return nil
}
