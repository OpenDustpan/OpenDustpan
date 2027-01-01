package jobstore

import (
	"context"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/notify"
)

// OpeningTx keeps the opening and both of its records in one transaction.
type OpeningTx interface {
	AppendNotice(ctx context.Context, ns namespace.Name, n notify.Notification) error
	OpenHold(ctx context.Context, key changehold.Key, code changehold.OpenCode, at time.Time) (bool, error)
	AppendAudit(ctx context.Context, entries []audit.Entry) error
}

// RestoredHold names a still-running hold with a verified restored owner.
type RestoredHold struct {
	Key       changehold.Key
	Namespace namespace.Name
	Tool      string
	Name      string
}

// OpenRestoredHolds uses the swap's exclusive write fence. No job body,
// replayed job event or live runner claim is needed. The swap separately
// fences orphan rows without disclosing their job IDs.
func OpenRestoredHolds(ctx context.Context, tx OpeningTx, now int64,
	page func(context.Context, changehold.Key, int) ([]RestoredHold, error),
) error {
	actor, ok := holdActor()
	if !ok {
		return identity.ErrDenied
	}
	var after changehold.Key
	for {
		rows, err := page(ctx, after, restorePage)
		if err != nil {
			return err
		}
		for _, r := range rows {
			unit, unitErr := identity.UnitObject(r.Tool, r.Namespace, r.Name)
			if unitErr != nil {
				return unitErr
			}
			e := holdOpening{
				key: r.Key, unit: unit.WithUnitID(r.Key.UnitID), at: time.UnixMilli(now).UTC(),
				by: actor.Subject, code: changehold.OpenRestored,
			}
			if _, openErr := e.open(ctx, tx); openErr != nil {
				return openErr
			}
			after = r.Key
		}
		if len(rows) < restorePage {
			return nil
		}
	}
}
