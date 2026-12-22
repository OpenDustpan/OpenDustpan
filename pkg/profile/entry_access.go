package profile

import (
	"fmt"
	"strconv"

	"go.yaml.in/yaml/v3"
)

// Access says which jobs get a static secret.
type Access string

const (
	// AccessRead gives the secret to a plan.
	AccessRead Access = "read"
	// AccessWrite gives the secret to an apply.
	AccessWrite Access = "write"
	// AccessDefault is the effective access of a secret with no $access: a plan
	// and an apply get it. No document holds this text.
	AccessDefault Access = "read+write (default)"
)

// parseAccess reads the value of $access.
func parseAccess(n *yaml.Node) (Access, error) {
	a := Access(n.Value)
	if n.Kind != yaml.ScalarNode || a != AccessRead && a != AccessWrite {
		return "", fmt.Errorf("%w: %s must be %q or %q", ErrInvalid, keyEntryAccess, AccessRead, AccessWrite)
	}

	return a, nil
}

// EffectiveAccess returns the access of a static secret, with the default when
// the entry has none. It is empty for a plain value.
func (e *Entry) EffectiveAccess() Access {
	if e.Secret && e.Access == "" {
		return AccessDefault
	}

	return e.Access
}

// Warning is one fact of a revision that a person may want to change. Code is
// stable, and Message is for people.
type Warning struct {
	Code    string
	Message string
}

// warningDefaultAccess is the code of the warning about secrets with no $access.
const warningDefaultAccess = "default-access"

// Warnings returns the warnings about the entries of one revision. A profile that
// holds a write secret separates plans from applies, so a secret with no $access
// is probably a mistake there.
func Warnings(entries []Entry) []Warning {
	writes, open := false, 0

	for i := range entries {
		switch entries[i].EffectiveAccess() {
		case AccessWrite:
			writes = true
		case AccessDefault:
			open++
		}
	}

	if !writes || open == 0 {
		return nil
	}

	text := strconv.Itoa(open) + " entries have no access. Plans receive them."
	if open == 1 {
		text = "1 entry has no access. Plans receive it."
	}

	return []Warning{{Code: warningDefaultAccess, Message: text}}
}
