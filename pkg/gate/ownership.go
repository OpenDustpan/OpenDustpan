package gate

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
)

const (
	// MaxOwnershipEntries is the most entries of the when of an ownership rule.
	MaxOwnershipEntries = 20
	// MaxOwnershipPaths is the most path globs of an ownership rule.
	MaxOwnershipPaths = 64
)

// OwnershipResult is the result of an entry of an ownership rule.
type OwnershipResult string

// The results of an entry.
const (
	// ResultAuto drops the requirement of the rule: the change needs no
	// approval of the owners.
	ResultAuto OwnershipResult = "auto"
	// ResultNever keeps the requirement of the rule.
	ResultNever OwnershipResult = "never"
)

// OwnershipEntry is one entry of the when of an ownership rule.
type OwnershipEntry struct {
	// If is a Cedar condition over the facts of change.planned.
	If string
	// Result is the result of the rule when If is true and the condition of
	// each entry before it is false.
	Result OwnershipResult
}

// Validate returns an error that wraps ErrInvalid for a rule with an ID that
// ParseID refuses, an unknown mode, more than MaxOwnershipPaths paths, a path
// outside the glob grammar of a path set, more than MaxOwnershipEntries entries,
// an entry with no condition or with no known result, no approver, the unit
// owners as an approver, a count outside 1 to 10, or a window that
// ParseFreshAuth refuses. It returns an error that wraps ErrLimit for paths
// above MaxPathSetBytes and for a condition above MaxConditionBytes. Each write
// path calls it, in the service and in the store.
func (r OwnershipRule) Validate() error {
	if _, err := ParseID(string(r.ID)); err != nil {
		return err
	}

	if err := r.Mode.validate(); err != nil {
		return err
	}

	if len(r.Paths) > MaxOwnershipPaths {
		return fmt.Errorf("%w: paths has %d globs; the limit is %d", ErrInvalid, len(r.Paths), MaxOwnershipPaths)
	}

	if err := validateGlobs("paths", r.Paths); err != nil {
		return err
	}

	if err := validateEntries(r.When); err != nil {
		return err
	}

	if r.Approvers.UnitOwners {
		return fmt.Errorf("%w: an ownership rule names groups and users, never unitOwners", ErrInvalid)
	}

	if r.Approvers.Empty() {
		return fmt.Errorf("%w: an ownership rule names at least one group or user", ErrInvalid)
	}

	if err := r.Approvers.Validate(); err != nil {
		return err
	}

	if err := validateCount(r.Count); err != nil {
		return err
	}

	return validateFresh(r.FreshAuth)
}

// hiddenInCondition reports whether r can make a condition look different from
// what it does. A condition can hold line breaks and tabs.
func hiddenInCondition(r rune) bool {
	return ident.IsHiddenRuneExcept(r, '\n', '\r', '\t')
}

// validateEntries checks the when of an ownership rule. The message names the
// position of the entry.
func validateEntries(entries []OwnershipEntry) error {
	if len(entries) > MaxOwnershipEntries {
		return fmt.Errorf("%w: when has %d entries; the limit is %d", ErrInvalid, len(entries), MaxOwnershipEntries)
	}

	for i, e := range entries {
		switch {
		case e.Result == "":
			return fmt.Errorf("%w: when[%d] has no result: give auto or never", ErrInvalid, i)
		case e.Result != ResultAuto && e.Result != ResultNever:
			return fmt.Errorf("%w: when[%d] has the result %.64q: give auto or never", ErrInvalid, i, e.Result)
		case strings.TrimSpace(e.If) == "":
			return fmt.Errorf("%w: when[%d] has no if: give a condition, or true for each change", ErrInvalid, i)
		case !utf8.ValidString(e.If) || strings.ContainsFunc(e.If, hiddenInCondition):
			return fmt.Errorf("%w: the if of when[%d] holds a hidden character", ErrInvalid, i)
		case len(e.If) > MaxConditionBytes:
			return fmt.Errorf("%w: the if of when[%d] is %d bytes, above %d", ErrLimit, i, len(e.If), MaxConditionBytes)
		}
	}

	return nil
}
