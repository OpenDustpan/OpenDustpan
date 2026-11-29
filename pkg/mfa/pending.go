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

// validFirstMethod reports whether m is a first method of the allowlist.
func validFirstMethod(m FirstMethod) bool {
	return m == FirstPassword || m == FirstLDAP
}

// Validate returns ErrInvalid for a new pending sign-in that a store must not
// hold: an ID without the prefix, an empty person, a first method that is not
// on the allowlist, a source address or a user agent that is too long, is not
// UTF-8 or holds a control character, a failure count other than 0, a zero
// time, an expiry that is not after the creation, or a lifetime above
// PendingLifetime. The source address and the user agent come from the
// request, and the store gives them back to the caller, which can show or log
// them. So they hold no control character, which includes CR and LF. The
// store itself writes neither value to the audit log. On ErrInvalid the adapter rolls back its
// transaction, and no denial audit entry is written for this refusal.
//
// Defense in depth: this check is one layer. It does not rely on the
// adapters, which check a stored row again when they read it, or on the
// service layer that calls the store. Each of those layers must refuse the
// same input without this one.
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

	if !validFirstMethod(p.Method) {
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
