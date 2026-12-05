package mfa

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
)

// PendingIDPrefix prefixes every pending sign-in ID.
const PendingIDPrefix = "psi-"

// MaxPendingIDLength is the most characters of a pending sign-in ID.
const MaxPendingIDLength = 128

// MaxPendingSourceIPBytes is the most bytes of the source address of a
// pending sign-in.
const MaxPendingSourceIPBytes = 64

// MaxPendingUserAgentBytes is the most bytes of the user agent of a pending
// sign-in.
const MaxPendingUserAgentBytes = 512

// Validate checks the fields of p that a store keeps. It changes nothing in
// its input. It returns ErrInvalid for the first rule that fails:
// an ID without the prefix PendingIDPrefix or not a valid ID, an empty or an
// invalid person ID, a first method that is not FirstPassword or FirstLDAP,
// a source address or a user agent that is too long, not UTF-8, or holds a
// control or hidden character, a failure count other than 0, a zero creation time or
// first-method time, an expiry that is not after the creation, and a lifetime
// above PendingLifetime.
func (p Pending) Validate() error {
	if !strings.HasPrefix(p.ID, PendingIDPrefix) || !ident.Valid(p.ID, MaxPendingIDLength) {
		return fmt.Errorf("%w: pending ID %q", ErrInvalid, p.ID)
	}

	// Defense in depth: ident.Valid refuses an empty text too. This check
	// stays so that a change of ident.Valid cannot let a pending sign-in with
	// no person reach a store; the stores check the person as well.
	if p.PersonID == "" || !ident.Valid(p.PersonID, MaxPendingIDLength) {
		return fmt.Errorf("%w: no person", ErrInvalid)
	}

	switch p.Method {
	case FirstPassword, FirstLDAP:
	default:
		return fmt.Errorf("%w: method %q", ErrInvalid, p.Method)
	}

	if err := validatePendingText(p.SourceIP, MaxPendingSourceIPBytes, "source address"); err != nil {
		return err
	}

	if err := validatePendingText(p.UserAgent, MaxPendingUserAgentBytes, "user agent"); err != nil {
		return err
	}

	if p.Failures != 0 {
		return fmt.Errorf("%w: %d failures", ErrInvalid, p.Failures)
	}

	return p.validateTimes()
}

func (p Pending) validateTimes() error {
	if p.CreatedAt.IsZero() || p.FirstAt.IsZero() {
		return fmt.Errorf("%w: no creation time or first-method time", ErrInvalid)
	}

	if !p.ExpiresAt.After(p.CreatedAt) {
		return fmt.Errorf("%w: the expiry is not after the creation", ErrInvalid)
	}

	if p.ExpiresAt.Sub(p.CreatedAt) > PendingLifetime {
		return fmt.Errorf("%w: lifetime above %s", ErrInvalid, PendingLifetime)
	}

	return nil
}

func validatePendingText(s string, limit int, what string) error {
	if len(s) > limit || !utf8.ValidString(s) {
		return fmt.Errorf("%w: %s is not valid UTF-8 of at most %d bytes", ErrInvalid, what, limit)
	}

	for _, r := range s {
		if ident.IsHiddenRune(r) {
			return fmt.Errorf("%w: %s holds a control or hidden character", ErrInvalid, what)
		}
	}

	return nil
}
