package dustpan

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/profile"
)

// errSourceTool reports a stored source whose ID is that of another tool.
var errSourceTool = errors.New("the stored source has another tool")

// profileUnits finds the stacks and workspaces for the profile service
// (profile.WithUnits). It finds the same live ones as a job start.
type profileUnits struct {
	units job.UnitResolver
	// deleted finds a deleted unit, or is nil for a store that lists none.
	deleted inventory.DeletedReader
}

// Unit gives the live unit of ref its stable ID.
func (u profileUnits) Unit(ctx context.Context, ref identity.Object) (identity.Object, error) {
	unit, err := u.units.Unit(ctx, ref)

	return unit, profileUnitError(err)
}

// StoredUnit finds the unit of stored by its stable ID. The unit can be live or
// deleted.
func (u profileUnits) StoredUnit(ctx context.Context, stored identity.Object) (identity.Object, error) {
	unit, err := u.units.UnitByID(ctx, stored.Namespace(), stored.UnitID())
	if !errors.Is(err, job.ErrNotFound) {
		return sameTool(unit, stored, err)
	}

	unit, err = u.deletedUnit(ctx, stored)
	if !errors.Is(err, inventory.ErrNotFound) {
		return unit, err
	}

	// A restore between the two reads hides the unit from both. So a unit is
	// gone only when it is still not live.
	unit, err = u.units.UnitByID(ctx, stored.Namespace(), stored.UnitID())

	return sameTool(unit, stored, err)
}

// sameTool returns the answer unit and err of a read by the ID of stored. The read
// does not take the tool, so a damaged row could name a unit of another tool. That
// is a fault, and never an unknown unit: a rollback skips an unknown one.
func sameTool(unit, stored identity.Object, err error) (identity.Object, error) {
	if err != nil {
		return unit, profileUnitError(err)
	}

	if unit.Tool() != stored.Tool() {
		return identity.Object{}, fmt.Errorf("%w: the source %s has the ID of %s", errSourceTool, stored, unit)
	}

	return unit, nil
}

// deletedUnit finds the deleted unit of stored, under its last name. It returns
// inventory.ErrNotFound for a unit that is not deleted.
func (u profileUnits) deletedUnit(ctx context.Context, stored identity.Object) (identity.Object, error) {
	if u.deleted == nil {
		return identity.Object{}, fmt.Errorf("find the deleted source %s: %w", stored, errNoDeletedFacts)
	}

	e, err := u.deleted.GetDeletedUnit(ctx, stored.Namespace(), stored.Tool(), stored.UnitID())
	if err != nil {
		return identity.Object{}, fmt.Errorf("find the deleted source %s: %w", stored, err)
	}

	unit, err := identity.UnitObject(e.Tool, e.Namespace, e.Name)
	if err != nil {
		return identity.Object{}, fmt.Errorf("deleted source %s: %w", stored, err)
	}

	return unit.WithUnitID(e.UnitID), nil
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
