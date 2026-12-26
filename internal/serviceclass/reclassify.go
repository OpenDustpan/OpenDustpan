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

// ErrReclassifyRefused reports a rule that matches existing persons, in a write
// with the value refuse.
var ErrReclassifyRefused = errors.New("the rule matches existing persons")

// ExistingPrincipals says what a rule write does when the rule matches existing
// persons. No value changes an existing person.
type ExistingPrincipals string

// Values of ExistingPrincipals.
const (
	// ExistingRefuse refuses the write when the rule matches an existing
	// person. It is the default.
	ExistingRefuse ExistingPrincipals = "refuse"
	// ExistingSkip writes the rule and leaves the existing persons as they are.
	ExistingSkip ExistingPrincipals = "skip"
)

// ParseExistingPrincipals returns the value that s names. An empty s gives
// the default ExistingRefuse. Another text gives ErrRuleInvalid with the
// values.
func ParseExistingPrincipals(s string) (ExistingPrincipals, error) {
	switch v := ExistingPrincipals(s); v {
	case "":
		return ExistingRefuse, nil
	case ExistingRefuse, ExistingSkip:
		return v, nil
	default:
		return "", fmt.Errorf("%w: existingPrincipals is %s: use refuse or skip", ErrRuleInvalid, ident.Echo(s))
	}
}

// MatchSet is the set of the existing persons that one rule matches. Only
// Preview makes one, so a set always belongs to its rule.
type MatchSet struct {
	digest  string
	ids     []string
	unknown int
}

// Preview returns the set of the persons of existing that r matches, sorted and
// each once. The caller gives each external principal. The set leaves out each
// service principal: its kind does not change. It returns ErrRuleInvalid for the
// zero rule, and ErrPrincipalInvalid for a principal that NewPrincipal did not
// make.
func (r Rule) Preview(existing []Principal) (MatchSet, error) {
	var none MatchSet

	if err := r.f.ID.Validate(); err != nil {
		return none, err
	}

	ids := make([]string, 0, len(existing))
	unknown := 0

	for i := range existing {
		p := existing[i]

		if p.f.Record.ID == "" {
			return none, invalid("a principal has no ID")
		}

		if p.f.Record.Kind != principal.KindPerson {
			continue
		}

		if p.f.Username == "" {
			unknown++
		}

		if r.f.Glob.Matches(p.f.Username) {
			ids = append(ids, p.f.Record.ID)
		}
	}

	slices.Sort(ids)
	ids = slices.Compact(ids)

	return MatchSet{digest: r.digest(ids), ids: ids, unknown: unknown}, nil
}

// digest returns the SHA-256 of the glob of r and of ids, in lowercase
// hex. Each part has its length in front of it, so two different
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

	add(r.f.Glob.pattern)
	add(ids...)

	sum := sha256.Sum256([]byte(b.String()))

	return hex.EncodeToString(sum[:])
}

// IDs returns a copy of the principal IDs, sorted.
func (s MatchSet) IDs() []string { return slices.Clone(s.ids) }

// Count returns the number of persons that the rule matches now.
func (s MatchSet) Count() int { return len(s.ids) }

// Unknown returns the number of existing persons whose external username the
// server does not know. The rule changes none of them, also not at their next
// sign-in. A caller that shows Count must show Unknown too, so that no one reads
// "none".
func (s MatchSet) Unknown() int { return s.unknown }

// Digest returns the digest of the rule and of the set. It is no digest of a
// rule with another glob.
func (s MatchSet) Digest() string { return s.digest }

// RefusedError is a refusal of a rule write with the number of existing persons
// that the rule matches. It unwraps to ErrReclassifyRefused.
type RefusedError struct {
	Count int
}

// Error names the refusal and the count.
func (e *RefusedError) Error() string {
	return fmt.Sprintf("%v: %d match now", ErrReclassifyRefused, e.Count)
}

// Unwrap returns ErrReclassifyRefused.
func (*RefusedError) Unwrap() error { return ErrReclassifyRefused }

// CheckExisting returns the set of the persons that r matches, for the answer
// and the audit entry of the write of r. It returns a *RefusedError when the
// set is not empty and the value Existing of r is not skip. A store calls it in
// the transaction of the write, with the principals that it read there. An error
// refuses the whole write.
func (r Rule) CheckExisting(existing []Principal) (MatchSet, error) {
	set, err := r.Preview(existing)
	if err != nil {
		return MatchSet{digest: "", ids: nil, unknown: 0}, err
	}

	if set.Count() > 0 && r.f.Existing != ExistingSkip {
		return MatchSet{digest: "", ids: nil, unknown: 0}, &RefusedError{Count: set.Count()}
	}

	return set, nil
}
