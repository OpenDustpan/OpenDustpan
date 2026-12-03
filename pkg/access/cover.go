package access

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/identity"
)

// coverProof is the reach that a cover check approved for a token-right
// grant or a member add. Only newCoverProof makes one, and it makes one only
// when the reach of the caller covers the reach of the target. The grant and
// the member add take it, so no write path can store a reach that no check
// compared.
type coverProof struct {
	reach    []HeldAction
	approved bool
}

// ApprovedReach returns the sorted set of action and object pairs that the
// check approved.
func (p *coverProof) ApprovedReach() []HeldAction {
	return slices.Clone(p.reach)
}

// newCoverProof returns the proof that holder covers target, and no missing
// actions, or a nil proof and the actions of target that holder does not
// hold. An error refuses the write as well: the check never skips.
func newCoverProof(ctx context.Context, holder, target Reach) (*coverProof, []HeldAction, error) {
	missing, err := holder.Missing(ctx, target)
	if err != nil {
		return nil, nil, fmt.Errorf("compare the reaches: %w", err)
	}

	if len(missing) > 0 {
		return nil, missing, nil
	}

	reach := target.heldActions()

	if _, err := EncodeApprovedReach(reach); err != nil {
		return nil, nil, err
	}

	return &coverProof{reach: reach, approved: true}, nil, nil
}

// heldActions returns the actions of r on each object, sorted by object then
// action.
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
		if c := strings.Compare(a.Object.String(), b.Object.String()); c != 0 {
			return c
		}

		return strings.Compare(string(a.Action), string(b.Action))
	})

	return reach
}

// TokenGrantNeedsCover reports whether a grant of role on obj is a
// token-right grant: a grant of a role with a delegation action on a service
// principal. Its holder acts as the principal with every grant that it has
// now or gets later, so the write must store the approved reach.
func TokenGrantNeedsCover(obj identity.Object, role Role) bool {
	kind, ok := KindOf(obj)

	return ok && kind == ObjectPrincipal && delegationAction(role)
}

// wireHeldAction is the stored form of one action of an approved reach.
type wireHeldAction struct {
	Action string `json:"action"`
	Object string `json:"object"`
}

// EncodeApprovedReach returns the text of reach for the approved_reach
// column: the action and object pairs, sorted, as a JSON array. An empty
// reach is "[]".
func EncodeApprovedReach(reach []HeldAction) (string, error) {
	wire := make([]wireHeldAction, len(reach))

	for i := range reach {
		if reach[i].Action == "" {
			return "", fmt.Errorf("%w: an approved reach has an empty action", ErrInvalid)
		}

		if reach[i].Object.String() == "" {
			return "", fmt.Errorf("%w: an approved reach has an empty object", ErrInvalid)
		}

		wire[i] = wireHeldAction{Action: string(reach[i].Action), Object: reach[i].Object.String()}
	}

	text, err := json.Marshal(wire)
	if err != nil {
		return "", fmt.Errorf("encode the approved reach: %w", err)
	}

	return string(text), nil
}

// DecodeApprovedReach reads the text of an approved_reach column. A row from
// another version or a restored backup is untrusted: the text must be a JSON
// array of action and object pairs, sorted and with no duplicate, and every
// object must parse. An empty text is an empty reach.
func DecodeApprovedReach(text string) ([]HeldAction, error) {
	if text == "" {
		return nil, nil
	}

	dec := json.NewDecoder(bytes.NewReader([]byte(text)))
	dec.DisallowUnknownFields()

	var wire []wireHeldAction
	if err := dec.Decode(&wire); err != nil {
		return nil, fmt.Errorf("%w: the approved reach is not a JSON array of actions and objects: %w", ErrInvalid, err)
	}

	if err := dec.Decode(new(struct{})); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: the approved reach has trailing text", ErrInvalid)
	}

	reach := make([]HeldAction, len(wire))
	for i := range wire {
		if wire[i].Action == "" {
			return nil, fmt.Errorf("%w: the approved reach has an empty action", ErrInvalid)
		}

		obj, err := identity.ParseObject(wire[i].Object)
		if err != nil {
			return nil, fmt.Errorf("%w: the approved reach has an object that does not parse: %w", ErrInvalid, err)
		}

		reach[i] = HeldAction{Action: identity.Action(wire[i].Action), Object: obj}
	}

	for i := 1; i < len(reach); i++ {
		before := reach[i-1]
		now := reach[i]

		if before.Object.String() > now.Object.String() ||
			(before.Object.String() == now.Object.String() && before.Action > now.Action) {
			return nil, fmt.Errorf("%w: the approved reach is not sorted", ErrInvalid)
		}

		if before == now {
			return nil, fmt.Errorf("%w: the approved reach has a duplicate action", ErrInvalid)
		}
	}

	return reach, nil
}

// GrantCovered returns g with the approved reach that text holds. The store
// calls it on the way in and on the way out. On the way in, a grant that the
// service marked with a proof must carry the reach that the check approved;
// a grant with no proof is a seed that no service wrote. On the way out, the
// text of the stored column is decoded, and a row from another version or a
// restored backup is refused when it does not parse.
func GrantCovered(g Grant, text string) (Grant, error) {
	if text == "" {
		if g.proof != nil {
			return Grant{}, fmt.Errorf("%w: the token-right grant carries no approved reach", ErrInvalid)
		}

		return g, nil
	}

	reach, err := DecodeApprovedReach(text)
	if err != nil {
		return Grant{}, err
	}

	return g.withCoverProof(&coverProof{reach: reach, approved: true}), nil
}

// ApprovedReachText returns the text of the approved reach of g, or "" when
// g carries no proof.
func ApprovedReachText(g Grant) (string, error) {
	if g.proof == nil || !g.proof.approved {
		return "", nil
	}

	return EncodeApprovedReach(g.proof.reach)
}
