package profile

import (
	"fmt"

	"go.yaml.in/yaml/v3"
)

// The access says which jobs get a static secret.
const (
	// AccessRead gives the secret to a plan.
	AccessRead = "read"
	// AccessWrite gives the secret to an apply.
	AccessWrite = "write"
	// AccessDefault is the effective access of a secret with no $access: a plan
	// and an apply get it. No document holds this text.
	AccessDefault = "read+write (default)"
)

// parseAccess reads the value of $access.
func parseAccess(n *yaml.Node) (string, error) {
	a := n.Value
	if n.Kind != yaml.ScalarNode || a != AccessRead && a != AccessWrite {
		return "", fmt.Errorf("%w: %s must be %q or %q", ErrInvalid, keyEntryAccess, AccessRead, AccessWrite)
	}

	return a, nil
}

// EffectiveAccess returns the access of a static secret, with the default when
// the entry has none. It is empty for a plain value.
func (e *Entry) EffectiveAccess() string {
	if e.Secret && e.Access == "" {
		return AccessDefault
	}

	return e.Access
}
