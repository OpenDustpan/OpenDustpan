package dustpan

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// profileUnits finds the stacks and workspaces for the profile service
// (profile.WithUnits). It finds the same live ones as a job start.
type profileUnits struct {
	units job.UnitResolver
}

// Unit gives the live unit of ref its stable ID.
func (u profileUnits) Unit(ctx context.Context, ref identity.Object) (identity.Object, error) {
	unit, err := u.units.Unit(ctx, ref)

	return unit, profileUnitError(err)
}

// UnitByID finds the live unit of ns with the stable ID id.
func (u profileUnits) UnitByID(ctx context.Context, ns namespace.Name, id string) (identity.Object, error) {
	unit, err := u.units.UnitByID(ctx, ns, id)

	return unit, profileUnitError(err)
}

func profileUnitError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, job.ErrNotFound):
		return profile.ErrUnknownObject
	default:
		return fmt.Errorf("find a stack or a workspace of a profile: %w", err)
	}
}
