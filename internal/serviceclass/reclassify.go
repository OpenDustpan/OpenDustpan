package serviceclass

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/principal"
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
	// ExistingApply classifies each person that matches at the write, also one
	// that an administrator made a person again. A rule that needs a sign-in
	// classifies each one at its next sign-in.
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

// ReclassifySet is the set of the existing persons that one rule would make
// service principals. Only Preview and Reclassify make one, so a set always
// belongs to its rule.
type ReclassifySet struct {
	digest  string
	ids     []string
	unknown int
}

// Preview returns the set of existing that r would classify, sorted and each
// once. The caller gives the principals of the home of the rule. The set leaves
// out each service principal: its kind does not change. For a rule whose matcher
// NeedsSignIn, the set names no principal: Unknown counts the persons that the
// rule may match. It returns ErrRuleInvalid for the zero rule, and
// ErrAccountInvalid for a principal of another home.
func (r Rule) Preview(existing []StoredPrincipal) (ReclassifySet, error) {
	var none ReclassifySet

	if err := r.f.Scope.Validate(); err != nil {
		return none, err
	}

	ids := make([]string, 0, len(existing))

	for i := range existing {
		p := existing[i]

		// Defense in depth: the query of the store reads one home. This check
		// stays so that a wrong query never shows or changes a principal of
		// another namespace. It does not rely on the query.
		if p.f.Key.IsZero() || p.f.Record.Namespace != r.f.Scope.Namespace() {
			return none, accountInvalid("a principal is not a principal of the home of the rule")
		}

		if p.f.Record.Kind != principal.KindPerson {
			continue
		}

		matched := r.f.Matcher.NeedsSignIn()
		if !matched {
			var err error
			if matched, err = r.f.Matcher.Matches(p.account()); err != nil {
				return none, err
			}
		}

		if matched {
			ids = append(ids, p.f.Record.ID)
		}
	}

	slices.Sort(ids)
	ids = slices.Compact(ids)

	if r.f.Matcher.NeedsSignIn() {
		return ReclassifySet{digest: r.digest(nil), ids: nil, unknown: len(ids)}, nil
	}

	return ReclassifySet{digest: r.digest(ids), ids: ids, unknown: 0}, nil
}

// digest returns the SHA-256 of the scope and the matcher of r and of ids, in
// lowercase hex. Each part has its length in front of it, so two different
// lists never give the same bytes. The IDs are stable, so a rename keeps the
// digest.
func (r Rule) digest(ids []string) string {
	var b strings.Builder

	add := func(parts ...string) {
		fmt.Fprintf(&b, "%d\n", len(parts))

		for _, p := range parts {
			fmt.Fprintf(&b, "%d:%s\n", len(p), p)
		}
	}

	add(r.f.Scope.Namespace().String(), string(r.f.Matcher.kind), r.f.Matcher.text)
	add(slices.Sorted(slices.Values(r.f.Matcher.values))...)
	add(ids...)

	sum := sha256.Sum256([]byte(b.String()))

	return hex.EncodeToString(sum[:])
}

// IDs returns a copy of the principal IDs, sorted.
func (s ReclassifySet) IDs() []string { return slices.Clone(s.ids) }

// Count returns the number of principals that the rule matches now.
func (s ReclassifySet) Count() int { return len(s.ids) }

// Unknown returns the number of existing principals that the rule may match.
// The server learns at the next sign-in of each one whether it does. A caller
// that shows Count must show Unknown too, so that no one reads "none".
func (s ReclassifySet) Unknown() int { return s.unknown }

// Digest returns the digest of the rule and of the set. A write with the value
// confirm sends it back. It is no digest of a rule with another scope or
// matcher.
func (s ReclassifySet) Digest() string { return s.digest }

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

// Reclassify returns the persons that the write of r classifies from existing,
// by the value Existing of r. expectedDigest is the digest of a preview: confirm
// needs it, and each other value refuses it. A store calls Reclassify in the
// transaction of the write, with the rule that it writes and the principals that
// it read there. An error refuses the whole write.
func (r Rule) Reclassify(existing []StoredPrincipal, expectedDigest string) (ReclassifySet, error) {
	var none ReclassifySet

	if r.f.Existing != ExistingConfirm && expectedDigest != "" {
		return none, fmt.Errorf("%w: expectedDigest needs the value confirm of existingPrincipals",
			ErrRuleInvalid)
	}

	set, err := r.Preview(existing)
	if err != nil {
		return none, err
	}

	switch r.f.Existing {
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
		// Defense in depth: StoredRule refuses an unknown value. This case
		// stays so that a value that skipped it classifies nothing. It does not
		// rely on that check.
		return none, fmt.Errorf("%w: unknown value %s of existingPrincipals", ErrRuleInvalid,
			ident.Echo(string(r.f.Existing)))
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
