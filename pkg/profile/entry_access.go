package profile

import (
	"fmt"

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
