package mfa

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"opendustpan.org/opendustpan/pkg/audit"
)

// Limits of an enrollment code.
const (
	// MinEnrollmentCodeLife is the shortest life of an enrollment code.
	MinEnrollmentCodeLife = 10 * time.Minute
	// MaxEnrollmentCodeLife is the longest life of an enrollment code.
	MaxEnrollmentCodeLife = 7 * 24 * time.Hour
	// DefaultEnrollmentCodeLife is the life of an enrollment code when the
	// administrator names none.
	DefaultEnrollmentCodeLife = time.Hour
	// MaxEnrollmentReason is the largest count of characters of a reason. The
	// audit entry of the issue holds the reason, so its limit is the one of an
	// entry.
	MaxEnrollmentReason = audit.MaxReasonLen
	// EnrollmentPruneBatch is the largest count of codes that one prune
	// deletes, so that one transaction stays short.
	EnrollmentPruneBatch = 500
)

// enrollmentCodePrefix is the prefix of the ID of an enrollment code.
const enrollmentCodePrefix = "enc-"

// maxIDLength is the largest size of an ID that a row holds, in bytes.
const maxIDLength = 128

// EnrollmentCode is one open enrollment code: the proof that lets a person
// with no factor enroll the first one. An administrator issues it. ID has the
// prefix "enc-". The value never holds the code or its digest.
type EnrollmentCode struct {
	CreatedAt time.Time
	ExpiresAt time.Time
	ID        string
	// PersonID is the principal ID of the person who can use the code.
	PersonID string
	// CreatedBy is the principal ID of the administrator who issued it.
	CreatedBy string
	// Reason is the text that the administrator gave.
	Reason string
}

// Validate returns ErrInvalid for a value that a store must not keep: a wrong
// ID, an empty person or issuer, a person who issues a code for their own
// account, a reason that is empty, too long or not printable text, and a life
// outside MinEnrollmentCodeLife to MaxEnrollmentCodeLife.
func (c *EnrollmentCode) Validate() error {
	life := c.ExpiresAt.Sub(c.CreatedAt)

	switch {
	case !validRowID(c.ID) || !strings.HasPrefix(c.ID, enrollmentCodePrefix) || c.ID == enrollmentCodePrefix:
		return fmt.Errorf("%w: the ID of an enrollment code", ErrInvalid)
	case !validRowID(c.PersonID):
		return fmt.Errorf("%w: the person of an enrollment code", ErrInvalid)
	case !validRowID(c.CreatedBy):
		return fmt.Errorf("%w: the issuer of an enrollment code", ErrInvalid)
	case c.PersonID == c.CreatedBy:
		return fmt.Errorf("%w: an administrator cannot issue an enrollment code for their own account", ErrInvalid)
	case c.CreatedAt.IsZero() || life < MinEnrollmentCodeLife || life > MaxEnrollmentCodeLife:
		return fmt.Errorf("%w: the life of an enrollment code is %s, want %s to %s",
			ErrInvalid, life, MinEnrollmentCodeLife, MaxEnrollmentCodeLife)
	}

	return ValidateEnrollmentReason(c.Reason)
}

// ValidateEnrollmentReason returns ErrInvalid for a reason that is empty, only
// blanks, larger than MaxEnrollmentReason, or that holds a character that does
// not print.
func ValidateEnrollmentReason(reason string) error {
	switch {
	case strings.TrimSpace(reason) == "":
		return fmt.Errorf("%w: an enrollment code needs a reason", ErrInvalid)
	case strings.ContainsFunc(reason, notPrintable):
		return fmt.Errorf("%w: the reason holds a character that does not print", ErrInvalid)
	}

	if err := audit.ValidateReason(reason); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}

	return nil
}

func notPrintable(r rune) bool { return !unicode.IsPrint(r) }

// validRowID reports whether id is an ID that a row can hold: 1 to maxIDLength
// bytes of lower-case letters, digits and "-".
func validRowID(id string) bool {
	if id == "" || len(id) > maxIDLength {
		return false
	}

	return !strings.ContainsFunc(id, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-'
	})
}
