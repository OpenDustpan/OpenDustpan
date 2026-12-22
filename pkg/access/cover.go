package access

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// errNoCoverProof is the cause of a refusal when a check has no cover proof.
var errNoCoverProof = fmt.Errorf("%w: the check has no cover proof", ErrEscalation)

// coverProof is the reach that a cover check approved. Only newCoverProof
// makes one, and it makes one only when the reach of the holder covers the
// reach of the target. A check that has no proof refuses the write.
type coverProof struct {
	reach []HeldAction
}

// ApprovedReach returns a copy of the sorted action and object pairs that
// the check approved.
func (p *coverProof) ApprovedReach() []HeldAction {
	return slices.Clone(p.reach)
}

// newCoverProof returns the proof that holder covers target, and no missing
// actions, or a nil proof and the actions of target that holder does not
// hold. An error gives no proof: the check never skips. It is the only
// caller of Reach.Missing outside of tests.
func newCoverProof(ctx context.Context, holder Reach, target TargetReach) (*coverProof, []HeldAction, error) {
	missing, err := holder.Missing(ctx, target)
	if err != nil {
		return nil, nil, fmt.Errorf("compare the reaches: %w", err)
	}

	if len(missing) > 0 {
		return nil, missing, nil
	}

	return &coverProof{reach: target.reach.heldActions()}, nil, nil
}

// requireCoverProof returns an error that wraps ErrEscalation when proof is
// nil.
//
// Defense in depth: newCoverProof returns no proof when the holder lacks an
// action, and the caller also reads the missing actions. This check stays so
// that a new caller cannot skip the proof.
func requireCoverProof(proof *coverProof) error {
	if proof == nil {
		return errNoCoverProof
	}

	return nil
}

// heldActions returns the actions of r on each object, sorted by action,
// then by Object.String(), then by the stable key of the object. Two units or
// two collections can have the same name and different stable IDs, for
// example after a delete and a new one with the same name. The stable key
// gives them one fixed order.
func (r Reach) heldActions() []HeldAction {
	reach := make([]HeldAction, 0, len(r.entries))

	for _, e := range r.entries {
		if e == nil {
			continue
		}

		for action := range e.actions {
			reach = append(reach, HeldAction{Action: action, Object: e.object})
		}
	}

	slices.SortFunc(reach, func(a, b HeldAction) int {
		if c := strings.Compare(string(a.Action), string(b.Action)); c != 0 {
			return c
		}

		if c := strings.Compare(a.Object.String(), b.Object.String()); c != 0 {
			return c
		}

		return strings.Compare(reachTarget(a.Object), reachTarget(b.Object))
	})

	return reach
}
