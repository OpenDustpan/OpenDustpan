package profile

import (
	"fmt"

	"go.yaml.in/yaml/v3"

	"opendustpan.org/opendustpan/pkg/job"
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
// the entry has none, and the access of an expression in a View. It is empty for a
// value that reads no secret.
func (e *Entry) EffectiveAccess() string {
	if e.Secret && e.Access == "" {
		return AccessDefault
	}

	return e.Access
}

// grantsPhase reports whether a job in phase gets the secret of e. A plan gets
// the access read and an apply the access write. Both get a secret with no
// access. No other phase gets a secret.
func grantsPhase(e *Entry, phase job.PhaseKind) bool {
	access, known := map[job.PhaseKind]string{job.PhasePlan: AccessRead, job.PhaseApply: AccessWrite}[phase]

	return known && (e.Access == "" || e.Access == access)
}

// OpenAccessCount returns the number of secrets with no $access, or 0 when no secret
// has the access write. A profile that holds a write secret separates plans from
// applies, so a secret with no $access is probably a mistake there.
func OpenAccessCount(entries []Entry) int {
	writes, count := false, 0

	for i := range entries {
		access := entries[i].EffectiveAccess()
		writes = writes || access == AccessWrite

		if entries[i].Secret && access == AccessDefault {
			count++
		}
	}

	if !writes {
		return 0
	}

	return count
}
