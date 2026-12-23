package serviceclass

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
	// ErrReclassifyUnknown reports a write with the value refuse or confirm
	// of a rule whose matches the server learns at the next sign-in of each
	// existing principal.
	ErrReclassifyUnknown = errors.New(
		"the server learns at the next sign-in which existing principals the rule matches: use skip or apply",
	)
	// ErrReclassifyLimit reports a set of more than MaxReclassified
	// principals.
	ErrReclassifyLimit = errors.New("the rule would classify too many existing principals in one write")
)

// ExistingPrincipals says what a rule write does to the existing principals
// that the rule matches.
type ExistingPrincipals string

// Values of ExistingPrincipals.
const (
	// ExistingRefuse refuses the write when the rule matches, or may match,
	// an existing principal. It is the default.
	ExistingRefuse ExistingPrincipals = "refuse"
	// ExistingSkip leaves the existing principals as they are.
	ExistingSkip ExistingPrincipals = "skip"
	// ExistingConfirm classifies the set of a preview, and only that set.
	ExistingConfirm ExistingPrincipals = "confirm"
	// ExistingApply classifies each principal that matches at the write. A
	// rule that needs a sign-in classifies each one at its next sign-in.
	ExistingApply ExistingPrincipals = "apply"
)

// ParseExistingPrincipals returns the value that s names. An empty s gives
// the default ExistingRefuse. Another text gives ErrRuleInvalid
// with the four values.
func ParseExistingPrincipals(s string) (ExistingPrincipals, error) {
	switch v := ExistingPrincipals(s); v {
	case "":
		return ExistingRefuse, nil
	case ExistingRefuse, ExistingSkip, ExistingConfirm, ExistingApply:
		return v, nil
	default:
		return "", fmt.Errorf("%w: existingPrincipals is %s: use refuse, skip, confirm or apply",
			ErrRuleInvalid, ident.Echo(s))
	}
}

// ReclassifySet is the set of the existing principals that a rule would
// classify.
type ReclassifySet struct {
	ids     []string
	unknown int
}

// NewReclassifySet returns the set of the principals of accounts that r would
// classify, sorted and each once. The caller gives the principals of the home
// of the rule. The set leaves out a principal of another home and one that has
// a classification. For a rule whose matcher NeedsSignIn, the set names no
// principal: Unknown counts the principals that the rule may match.
func NewReclassifySet(r Rule, existing []Principal) ReclassifySet {
	ids := make([]string, 0, len(existing))

	for i := range existing {
		p := existing[i]
		if p.Record.Namespace != r.f.Scope.Namespace() || !p.Classification.IsZero() {
			continue
		}

		if r.f.Matcher.NeedsSignIn() || r.f.Matcher.Matches(p.Account()) {
			ids = append(ids, p.Record.ID)
		}
	}

	slices.Sort(ids)
	ids = slices.Compact(ids)

	if r.f.Matcher.NeedsSignIn() {
		return ReclassifySet{ids: nil, unknown: len(ids)}
	}

	return ReclassifySet{ids: ids, unknown: 0}
}

// IDs returns a copy of the principal IDs, sorted.
func (s ReclassifySet) IDs() []string { return slices.Clone(s.ids) }

// Count returns the number of principals that the rule matches now.
func (s ReclassifySet) Count() int { return len(s.ids) }

// Unknown returns the number of existing principals that the rule may match.
// The server learns at the next sign-in of each one whether it does. A caller
// that shows Count must show Unknown too, so that no one reads "none".
func (s ReclassifySet) Unknown() int { return s.unknown }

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

// ReclassifyError is a refusal of a rule write with the counts of the current
// set. It unwraps to ErrReclassifyRefused, ErrReclassifyStale,
// ErrReclassifyUnknown or ErrReclassifyLimit.
type ReclassifyError struct {
	cause   error
	Count   int
	Unknown int
}

// Error names the refusal and the count.
func (e *ReclassifyError) Error() string {
	if e.Unknown > 0 {
		return fmt.Sprintf("%v: the rule may match %d existing principals", e.cause, e.Unknown)
	}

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
	none := ReclassifySet{ids: nil, unknown: 0}

	if v != ExistingConfirm && expectedDigest != "" {
		return none, fmt.Errorf("%w: expectedDigest needs the value confirm of existingPrincipals",
			ErrRuleInvalid)
	}

	switch v {
	case ExistingRefuse:
		return none, set.refuseAny()
	case ExistingSkip:
		return none, nil
	case ExistingConfirm:
		if err := set.confirm(expectedDigest); err != nil {
			return none, err
		}
	case ExistingApply:
	default:
		// Defense in depth: ParseExistingPrincipals refuses an unknown value
		// at the boundary. This case stays so that a value that skipped it
		// classifies nothing. It does not rely on that check.
		return none, fmt.Errorf("%w: unknown value %s of existingPrincipals", ErrRuleInvalid,
			ident.Echo(string(v)))
	}

	if set.Count() > MaxReclassified {
		return none, set.refusal(ErrReclassifyLimit)
	}

	return set, nil
}

// refuseAny returns a refusal when the rule matches, or may match, an existing
// principal.
func (s ReclassifySet) refuseAny() error {
	switch {
	case s.unknown > 0:
		return s.refusal(ErrReclassifyUnknown)
	case s.Count() > 0:
		return s.refusal(ErrReclassifyRefused)
	default:
		return nil
	}
}

// confirm returns a refusal when digest is not the digest of s, or when s does
// not name each principal that the rule may match: a digest of such a set
// confirms nothing.
func (s ReclassifySet) confirm(digest string) error {
	if s.unknown > 0 {
		return s.refusal(ErrReclassifyUnknown)
	}

	// The digest of a set is no secret, so the comparison needs no constant
	// time.
	if s.Digest() != digest {
		return s.refusal(ErrReclassifyStale)
	}

	return nil
}

// refusal returns the refusal cause with the counts of s.
func (s ReclassifySet) refusal(cause error) error {
	return &ReclassifyError{cause: cause, Count: s.Count(), Unknown: s.unknown}
}
