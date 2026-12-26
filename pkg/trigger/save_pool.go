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

func (m *Manager) checkPool(ctx context.Context, c *saveCall, t *Trigger, obj identity.Object) error {
	if !c.matchesTrigger(t) {
		return ErrInvalid
	}
	if m.pools == nil {
		return errTriggerPools
	}
	pools, err := m.pools.Pools(ctx, t.Unit.Namespace)
	if errors.Is(err, namespace.ErrUnavailable) {
		return fmt.Errorf("%w: %w", errTriggerPools, namespace.ErrUnavailable)
	}
	if err != nil {
		return errTriggerPools
	}

	// Defense in depth: grants and the saver record can change during the
	// pool read. Check again before disclosing the result or saving the row.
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

	for i := range pools {
		// Defense in depth: a restored pool can belong to another namespace.
		if runner.CheckJobPool(&pools[i], t.Unit.Namespace) == nil {
			return nil
		}
	}
	return runner.ErrPoolRequired
}

// Defense in depth: the store checks the unit and kind on write. Do not
// read pools for a different unit or trigger if a lookup returned a bad row.
func (c *saveCall) matchesTrigger(t *Trigger) bool {
	return t.Unit.Namespace == c.in.Namespace && t.Unit.ID == c.in.UnitID &&
		(c.old == nil || (c.old.ID == t.ID && c.old.Unit == t.Unit && c.old.Kind == t.Kind))
}
