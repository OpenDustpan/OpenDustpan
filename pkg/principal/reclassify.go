package principal

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
)

// MaxReclassified is the most existing principals that one rule write
// classifies. The audit entry of the write lists each of them, so the bound
// keeps the entry inside the limits of the audit log.
const MaxReclassified = 10000

// Sentinel errors of a rule write that would classify existing principals.
var (
	// ErrReclassifyRefused reports a rule that would classify existing
	// principals, in a write with the value refuse.
	ErrReclassifyRefused = errors.New("the rule would classify existing principals")
	// ErrReclassifyStale reports a write with the value confirm whose digest
	// is not the digest of the current set.
	ErrReclassifyStale = errors.New("the set of principals changed after the preview")
	// ErrReclassifyLimit reports a set of more than MaxReclassified
	// principals.
	ErrReclassifyLimit = errors.New("the rule would classify too many existing principals in one write")
)

// ExistingPrincipals says what a rule write does to the existing principals
// that the rule matches.
type ExistingPrincipals string

// Values of ExistingPrincipals.
const (
	// ExistingRefuse refuses the write when the rule matches an existing
	// principal. It is the default.
	ExistingRefuse ExistingPrincipals = "refuse"
	// ExistingSkip leaves the existing principals as they are.
	ExistingSkip ExistingPrincipals = "skip"
	// ExistingConfirm classifies the set of a preview, and only that set.
	ExistingConfirm ExistingPrincipals = "confirm"
	// ExistingApply classifies each principal that matches at the write.
	ExistingApply ExistingPrincipals = "apply"
)

// ParseExistingPrincipals returns the value that s names. An empty s gives
// the default ExistingRefuse. Another text gives ErrClassificationInvalid
// with the four values.
func ParseExistingPrincipals(s string) (ExistingPrincipals, error) {
	switch v := ExistingPrincipals(s); v {
	case "":
		return ExistingRefuse, nil
	case ExistingRefuse, ExistingSkip, ExistingConfirm, ExistingApply:
		return v, nil
	default:
		return "", fmt.Errorf("%w: existingPrincipals is %s: use refuse, skip, confirm or apply",
			ErrClassificationInvalid, ident.Echo(s))
	}
}

// ReclassifySet is the set of the existing principals that a rule would
// classify.
type ReclassifySet struct {
	ids []string
}

// NewReclassifySet returns the set of ids, sorted and each once.
func NewReclassifySet(ids []string) ReclassifySet {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)

	return ReclassifySet{ids: slices.Compact(sorted)}
}

// IDs returns a copy of the principal IDs, sorted.
func (s ReclassifySet) IDs() []string { return slices.Clone(s.ids) }

// Count returns the number of principals.
func (s ReclassifySet) Count() int { return len(s.ids) }

// Digest returns the SHA-256 of the sorted IDs, each with a line feed after
// it, in lowercase hex. The IDs are stable, so a rename keeps the digest.
func (s ReclassifySet) Digest() string {
	var b strings.Builder

	for _, id := range s.ids {
		b.WriteString(id)
		b.WriteByte('\n')
	}

	sum := sha256.Sum256([]byte(b.String()))

	return hex.EncodeToString(sum[:])
}

// ReclassifyError is a refusal of a rule write with the count of the current
// set. It unwraps to ErrReclassifyRefused, ErrReclassifyStale or
// ErrReclassifyLimit.
type ReclassifyError struct {
	cause error
	Count int
}

// Error names the refusal and the count.
func (e *ReclassifyError) Error() string {
	return fmt.Sprintf("%v: the rule matches %d existing principals now", e.cause, e.Count)
}

// Unwrap returns the sentinel of the refusal.
func (e *ReclassifyError) Unwrap() error { return e.cause }

// Decide returns the principals that a write with the value v classifies from
// the current set. expectedDigest is the digest of a preview: confirm needs
// it, and each other value refuses it. A store calls Decide in the
// transaction of the write, with the set that it read there. An error refuses
// the whole write.
func (v ExistingPrincipals) Decide(set ReclassifySet, expectedDigest string) (ReclassifySet, error) {
	none := ReclassifySet{ids: nil}

	if v != ExistingConfirm && expectedDigest != "" {
		return none, fmt.Errorf("%w: expectedDigest needs the value confirm of existingPrincipals",
			ErrClassificationInvalid)
	}

	switch v {
	case ExistingRefuse:
		if set.Count() > 0 {
			return none, &ReclassifyError{cause: ErrReclassifyRefused, Count: set.Count()}
		}

		return none, nil
	case ExistingSkip:
		return none, nil
	case ExistingConfirm:
		// The digest of a set is no secret, so the comparison needs no
		// constant time.
		if set.Digest() != expectedDigest {
			return none, &ReclassifyError{cause: ErrReclassifyStale, Count: set.Count()}
		}
	case ExistingApply:
	default:
		// Defense in depth: ParseExistingPrincipals refuses an unknown value
		// at the boundary. This case stays so that a value that skipped it
		// classifies nothing. It does not rely on that check.
		return none, fmt.Errorf("%w: unknown value %s of existingPrincipals", ErrClassificationInvalid,
			ident.Echo(string(v)))
	}

	if set.Count() > MaxReclassified {
		return none, &ReclassifyError{cause: ErrReclassifyLimit, Count: set.Count()}
	}

	return set, nil
}
