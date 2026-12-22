package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/notifystore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/notify"
)

// FilterUnit implements notify.FilterObjects. It reads the live unit by its
// stable ID and by the namespace ID of scope, so a unit of another namespace,
// or of a namespace with the same name and another ID, answers
// notify.ErrNotFound.
func (k NotificationStore) FilterUnit(ctx context.Context, scope notify.Scope, id string) (notify.FilterUnit, error) {
	if err := notifystore.FilterLookup(scope, id, notify.ValidUnitID); err != nil {
		return notify.FilterUnit{}, err
	}

	k.s.mu.RLock()
	defer k.s.mu.RUnlock()

	row, err := k.s.queries.GetNotificationFilterUnit(ctx, db.GetNotificationFilterUnitParams{
		UnitID: id, NamespaceID: scope.ID().String(),
	})

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return notify.FilterUnit{}, fmt.Errorf("unit %s: %w", id, notify.ErrNotFound)
	case err != nil:
		return notify.FilterUnit{}, fmt.Errorf("select unit %s: %w", id, err)
	}

	return notifystore.FilterUnit(id, notifystore.FilterUnitRow{
		Namespace: row.Namespace, Tool: row.Tool, Name: row.Name, UnitID: row.UnitID, CollectionID: row.CollectionID,
	})
}

// FilterReference implements notify.FilterObjects. It reads the unit or the
// collection of e by its stable ID and by the namespace ID of scope.
func (k NotificationStore) FilterReference(
	ctx context.Context, scope notify.Scope, e notify.ObjectEntry,
) (string, error) {
	switch e.Kind() {
	case notify.EntryUnit:
		u, err := k.FilterUnit(ctx, scope, e.ID())
		if err != nil {
			return "", err
		}

		return u.Reference, nil
	case notify.EntryCollection:
		return k.filterCollection(ctx, scope, e.ID())
	case notify.EntrySettings:
		return "", nil
	default:
		return "", fmt.Errorf("%w: unknown filter entry kind %q", notify.ErrInvalid, e.Kind())
	}
}

// filterCollection reads the reference of the collection id of the namespace
// of scope.
func (k NotificationStore) filterCollection(ctx context.Context, scope notify.Scope, id string) (string, error) {
	if err := notifystore.FilterLookup(scope, id, notify.ValidCollectionID); err != nil {
		return "", err
	}

	k.s.mu.RLock()
	defer k.s.mu.RUnlock()

	row, err := k.s.queries.GetNotificationFilterCollection(ctx, db.GetNotificationFilterCollectionParams{
		ID: id, NamespaceID: scope.ID().String(),
	})

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", fmt.Errorf("collection %s: %w", id, notify.ErrNotFound)
	case err != nil:
		return "", fmt.Errorf("select collection %s: %w", id, err)
	}

	return row.Namespace + "/" + row.Name, nil
}
