package trigger

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

var errTriggerPools = errors.New("cannot read the runner pools for a trigger")

// checkPool refuses the save of a trigger that is on in a namespace with no
// runner pool for jobs. A trigger that is off starts no job, so checkPool reads
// no pool for it: a person can always turn a trigger off, also when the pools
// cannot be read. The other checks of checkPool stay for each save.
func (m *Manager) checkPool(ctx context.Context, c *saveCall, t *Trigger, obj identity.Object) error {
	if !c.matchesTrigger(t) {
		return ErrInvalid
	}
	pools, err := m.poolsFor(ctx, t)
	if err != nil {
		return err
	}

	// Defense in depth: grants and the saver record can change during the
	// reads of the limits, the fence and the pools. Check again before disclosing the result or saving the row.
	ctx = access.WithoutRequestCache(ctx)
	err = m.authorize(ctx, c.caller, obj, SettingsAction, StartAction)
	if err != nil {
		return err
	}
	if t.Kind == KindFollows {
		if _, err = m.authorizeUnit(ctx, c.caller, t.Source, identity.ActionUnitRead); err != nil {
			return err
		}
	}
	err = m.savers.CheckSave(ctx, *t)
	if err != nil {
		return err
	}

	if !t.Enabled {
		return nil
	}
	for i := range pools {
		// Defense in depth: a restored pool can belong to another namespace.
		if runner.CheckJobPool(&pools[i], t.Unit.Namespace) == nil {
			return nil
		}
	}
	return runner.ErrPoolRequired
}

// poolsFor reads the runner pools that a save of t needs: none for a trigger
// that is off.
func (m *Manager) poolsFor(ctx context.Context, t *Trigger) ([]runner.Pool, error) {
	if !t.Enabled {
		return nil, nil
	}
	if m.pools == nil {
		return nil, errTriggerPools
	}
	pools, err := m.pools.Pools(ctx, t.Unit.Namespace)
	if errors.Is(err, namespace.ErrUnavailable) {
		return nil, fmt.Errorf("%w: %w", errTriggerPools, namespace.ErrUnavailable)
	}
	if err != nil {
		return nil, errTriggerPools
	}
	return pools, nil
}

// Defense in depth: the store checks the unit and kind on write. Do not
// read pools for a different unit or trigger if a lookup returned a bad row.
func (c *saveCall) matchesTrigger(t *Trigger) bool {
	return t.Unit.Namespace == c.in.Namespace && t.Unit.ID == c.in.UnitID &&
		(c.old == nil || (c.old.ID == t.ID && c.old.Unit == t.Unit && c.old.Kind == t.Kind))
}
