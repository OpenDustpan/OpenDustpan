package limitgroups

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
	"opendustpan.org/opendustpan/pkg/identity"
)

// Reach decides, over an authorizer, whether the author of an access limit
// may name its groups. Its method CheckLimitGroupReach is the LimitGroups
// check of gate.ConfigServiceConfig. A caller may name a
// group in an access limit when the access decision allows the caller
// server:manage-groups on the server: a change of the members of that group
// can lift the limit, and only such a caller may change them.
type Reach struct {
	authz identity.Authorizer
}

// NewReach returns a Reach over authz.
func NewReach(authz identity.Authorizer) Reach {
	return Reach{authz: authz}
}

// CheckLimitGroupReach returns nil when text names no group, and when caller
// may manage groups. It returns gate.ErrLimitGroupReach when caller may not,
// and an error that wraps gate.ErrUnavailable when the decision fails. A
// site administrator
// passes. It returns an error that wraps gate.ErrLimitMembership for a text
// whose groups it cannot read: fail closed. The service checks the text
// with the engine first, so such a text does not reach this check through
// the service.
func (r Reach) CheckLimitGroupReach(ctx context.Context, caller identity.Principal, text string) error {
	groups, err := cedargo.LimitGroupDirections(text)
	if err != nil {
		return fmt.Errorf("%w: read the groups of the access limit: %w", gate.ErrLimitMembership, err)
	}

	if len(groups) == 0 {
		return nil
	}

	if caller.Admin {
		return nil
	}

	// Defense in depth: NewConfigService does not check this port, and a
	// Reach with no authorizer must refuse, not allow.
	if r.authz == nil {
		return fmt.Errorf("%w: no authorizer decides who may manage groups", gate.ErrUnavailable)
	}

	err = r.authz.Authorize(ctx, caller, identity.ActionServerManageGroups, identity.ServerObject())
	switch {
	case err == nil:
		return nil
	case errors.Is(err, identity.ErrDenied):
		return gate.ErrLimitGroupReach
	default:
		// The decision failed: this is an internal error, not a refusal of
		// the caller. It still refuses the save.
		return fmt.Errorf("%w: decide whether the author may manage groups: %w", gate.ErrUnavailable, err)
	}
}
