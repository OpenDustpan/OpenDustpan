package job

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/objectcontext"
)

// ownerIDs holds the owners of one gate for this approval only. The approval
// stores the names of the gates that it can fill, never these IDs.
type ownerIDs struct {
	principals []string
	groups     []string
}

// approvalOwners reads each gate at its own scope. Resolve each group name
// only once for this approval, even when two scopes name the same group.
func (s *service) approvalOwners(ctx context.Context, unit identity.Object, gates []Gate) ([]ownerIDs, error) {
	out := make([]ownerIDs, len(gates))
	names := make(map[string]string)

	for i := range gates {
		g := &gates[i]
		if !g.UnitOwners {
			continue
		}

		// Defense in depth: a restored job can bypass the decider. Never
		// substitute a wider or narrower scope for a missing scope.
		if g.Scope.IsZero() || s.owners == nil {
			return nil, fmt.Errorf("%w: cannot read the owners of the unit at the required scope", identity.ErrDenied)
		}

		owners, err := s.owners.UnitOwners(ctx, unit, g.Scope)
		if err != nil {
			return nil, fmt.Errorf("%w: read the owners of the unit: %w", identity.ErrDenied, err)
		}

		for _, owner := range owners {
			if err := s.addOwner(ctx, &out[i], owner, names); err != nil {
				return nil, err
			}
		}
	}

	return out, nil
}

func (s *service) addOwner(ctx context.Context, ids *ownerIDs, raw string, names map[string]string) error {
	owner, err := objectcontext.ParseOwner(raw)
	if err != nil {
		return fmt.Errorf("%w: invalid unit owner", identity.ErrDenied)
	}

	switch owner.Kind {
	case objectcontext.OwnerPrincipal:
		ids.principals = append(ids.principals, owner.Value)
	case objectcontext.OwnerGroup:
		id, found := names[owner.Value]
		if !found {
			id, err = s.ownerGroupID(ctx, owner.Value)
			if err != nil {
				return err
			}

			names[owner.Value] = id
		}

		if id != "" {
			ids.groups = append(ids.groups, id)
		}
	case objectcontext.OwnerText:
		// A text owner counts no one.
	default:
		return fmt.Errorf("%w: unknown owner kind", identity.ErrDenied)
	}

	return nil
}

func (s *service) ownerGroupID(ctx context.Context, name string) (string, error) {
	if s.groupNames == nil {
		return "", fmt.Errorf("%w: this server cannot resolve owner groups", identity.ErrDenied)
	}

	id, err := s.groupNames.GroupIDOf(ctx, name)
	switch {
	case errors.Is(err, ErrNotFound):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("%w: read the ID of the owner group: %w", identity.ErrDenied, err)
	case id == "":
		return "", fmt.Errorf("%w: the owner group has no ID", identity.ErrDenied)
	}

	return id, nil
}
