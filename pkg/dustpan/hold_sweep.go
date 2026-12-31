package dustpan

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	holdSweepName              = "change-hold.open"
	kindHoldSweep durable.Kind = holdSweepName
)

type holdSweepStore interface {
	changehold.Scanner
	changehold.Opener
}

// holdSweep works from holds alone. A dead runner may leave no readable
// job or subsequent event to trigger reconciliation.
type holdSweep struct {
	holds      holdSweepStore
	units      inventory.Reader
	namespaces namespace.Store
	auth       identity.Authorizer
	pageSize   int32
}

func newHoldSweep(cfg *settings) *holdSweep {
	holds, ok := cfg.jobStore.(holdSweepStore)
	if !ok || cfg.durableStore == nil || cfg.inventoryReader == nil || cfg.namespaceStore == nil ||
		cfg.authorizer == nil {
		return nil
	}

	return &holdSweep{
		holds: holds, units: cfg.inventoryReader, namespaces: cfg.namespaceStore,
		auth: cfg.authorizer, pageSize: job.DefaultReconcileBatch,
	}
}

func (h *holdSweep) kind() durable.KindSpec {
	return durable.KindSpec{
		Kind: kindHoldSweep, Version: jobScheduleVersion, MinVersion: jobScheduleVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				return nil, h.run(ctx)
			}},
		}, EndStuck: nil,
	}
}

// Advance past every candidate, including a refusal or a vanished unit.
// Report the first failure after giving later pages a chance to open.
func (h *holdSweep) run(ctx context.Context) error {
	var after changehold.Key
	var first error

	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("scan change holds: %w", err)
		}

		rows, err := h.holds.ListExpiredHolds(ctx, after, h.pageSize)
		if err != nil {
			return fmt.Errorf("scan expired change holds: %w", err)
		}

		for _, row := range rows {
			if err := h.open(ctx, row); err != nil && first == nil {
				first = fmt.Errorf("open change hold: %w", err)
			}
		}

		if len(rows) < int(h.pageSize) {
			return first
		}

		after = rows[len(rows)-1].Key
	}
}

// Resolve the live unit by ID. The writer checks job.reconcile authority
// and rechecks the unit and the lease under the namespace fence.
func (h *holdSweep) open(ctx context.Context, c changehold.Candidate) error {
	e, err := h.units.GetUnit(ctx, c.Key.UnitID)
	if errors.Is(err, inventory.ErrUnitNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read held unit: %w", err)
	}

	ns, err := h.namespaces.GetNamespace(ctx, e.Namespace)
	if err != nil {
		return fmt.Errorf("read held namespace: %w", err)
	}

	if e.UnitID != c.Key.UnitID || e.Tool != c.Tool || ns.Name != e.Namespace || ns.ID.String() != c.NamespaceID {
		return changehold.ErrInvalid
	}

	obj, err := identity.UnitObject(e.Tool, e.Namespace, e.Name)
	if err != nil {
		return fmt.Errorf("identify held unit: %w", err)
	}

	_, err = h.holds.OpenExpiredHold(ctx, changehold.Opening{
		Candidate: c, Unit: obj.WithUnitID(e.UnitID), Fence: ns.Fence(),
	}, h.auth)
	if err != nil {
		return fmt.Errorf("write expired hold: %w", err)
	}

	return nil
}
