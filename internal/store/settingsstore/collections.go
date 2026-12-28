package settingsstore

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// CollectionRow is the stored unit defaults of a collection.
type CollectionRow struct {
	Namespace    string
	CollectionID string
	ApplyTiming  string
	// ForbidTimingOverride is true when no unit of the collection can have another
	// apply timing.
	ForbidTimingOverride bool

	Version     int64
	UpdatedAtMs int64
}

// CollectionTx reads and writes the defaults rows of collections.
type CollectionTx interface {
	// CollectionID returns the stable ID of the collection obj, by its name, and false
	// when it does not exist.
	CollectionID(ctx context.Context, obj identity.Object) (string, bool, error)
	// CollectionOfUnit returns the collection that holds the unit, with its stable ID, and
	// false when none does.
	CollectionOfUnit(ctx context.Context, ns namespace.Name, unitID string) (identity.Object, bool, error)
	// CollectionDefaults returns the defaults row of the collection, and false when none.
	CollectionDefaults(ctx context.Context, ns namespace.Name, collectionID string) (CollectionRow, bool, error)
	// InsertCollectionDefaults stores r as the first defaults row of its collection. It
	// returns false when a row exists.
	InsertCollectionDefaults(ctx context.Context, r CollectionRow) (bool, error)
	// UpdateCollectionDefaults replaces the defaults row when its version is expected,
	// and sets the version to expected + 1. It returns false when no row matches.
	UpdateCollectionDefaults(ctx context.Context, r CollectionRow, expected int64) (bool, error)
}

// ReadLevels returns the levels above unit, as unitsettings.Store.Levels says. The
// caller runs it in one transaction.
func ReadLevels(ctx context.Context, tx Tx, unit identity.Object) (unitsettings.Levels, error) {
	id, err := resolve(ctx, tx, unit)
	if err != nil {
		return emptyLevels(unit.Namespace()), err
	}

	return levelsOfUnit(ctx, tx, unit.Namespace(), id)
}

// levelsOfUnit returns the levels above the unit unitID of ns.
func levelsOfUnit(ctx context.Context, tx Tx, ns namespace.Name, unitID string) (unitsettings.Levels, error) {
	none := emptyLevels(ns)

	c, found, err := tx.CollectionOfUnit(ctx, ns, unitID)
	if err != nil {
		return none, err
	}

	if !found {
		defaults, readErr := ReadDefaults(ctx, tx, ns)
		if readErr != nil {
			return none, readErr
		}

		none.Namespace = defaults

		return none, nil
	}

	return levelsOf(ctx, tx, c)
}

// ReadCollectionLevels returns the defaults of c and of its namespace, as
// unitsettings.Store.CollectionLevels says. The caller runs it in one transaction.
func ReadCollectionLevels(ctx context.Context, tx Tx, c identity.Object) (unitsettings.Levels, error) {
	if err := resolveCollection(ctx, tx, c); err != nil {
		return emptyLevels(c.Namespace()), err
	}

	return levelsOf(ctx, tx, c)
}

// levelsOf reads the defaults of c and of its namespace.
func levelsOf(ctx context.Context, tx Tx, c identity.Object) (unitsettings.Levels, error) {
	none := emptyLevels(c.Namespace())

	defaults, err := ReadDefaults(ctx, tx, c.Namespace())
	if err != nil {
		return none, err
	}

	row, found, err := tx.CollectionDefaults(ctx, c.Namespace(), c.CollectionID())
	if err != nil {
		return none, err
	}

	stored := emptyCollection(c)
	if found {
		stored = collectionOf(c, row)
	}

	// Defense in depth: the write checks the defaults before it stores them. This check
	// stays so that a row of a restore or of another version fails closed.
	if err := stored.Validate(); err != nil {
		return none, fmt.Errorf("stored unit defaults of a collection: %w", err)
	}

	return unitsettings.Levels{Namespace: defaults, Collection: stored}, nil
}

// resolveCollection checks that the live collection with the name of c has the stable ID
// of c. It returns unitsettings.ErrInvalid for a reference that is not a collection with
// an ID, and unitsettings.ErrUnknownCollection for the rest.
func resolveCollection(ctx context.Context, tx CollectionTx, c identity.Object) error {
	if !c.IsCollection() || c.CollectionID() == "" {
		return fmt.Errorf("%w: the defaults need a collection reference with a stable ID", unitsettings.ErrInvalid)
	}

	id, found, err := tx.CollectionID(ctx, c)
	if err != nil {
		return err
	}

	if !found || id != c.CollectionID() {
		return unitsettings.ErrUnknownCollection
	}

	return nil
}

// WriteCollectionDefaults stores d as the defaults of its collection, as
// unitsettings.Store.SetCollectionDefaults says. It returns the levels after the write
// and the audit entry that the adapter must append in the same transaction. The entry is
// nil when the write changes nothing.
func WriteCollectionDefaults(
	ctx context.Context, tx Tx, d *unitsettings.CollectionDefaults, expected int64, e audit.Entry,
) (unitsettings.Levels, *audit.Entry, error) {
	none := emptyLevels(d.Collection.Namespace())

	if err := d.Validate(); err != nil {
		return none, nil, err
	}

	if err := resolveCollection(ctx, tx, d.Collection); err != nil {
		return none, nil, err
	}

	levels, err := levelsOf(ctx, tx, d.Collection)
	if err != nil {
		return none, nil, err
	}

	old := levels.Collection
	if old.Version != expected {
		return none, nil, unitsettings.ErrConflict
	}

	if unitsettings.SameCollectionDefaults(&old, d) {
		return levels, nil, nil
	}

	if overrideErr := unitsettings.CheckCollectionOverride(&old, d, levels.Namespace); overrideErr != nil {
		return none, nil, overrideErr
	}

	row := CollectionRow{
		Namespace: d.Collection.Namespace().String(), CollectionID: d.Collection.CollectionID(),
		ApplyTiming: string(d.ApplyTiming), ForbidTimingOverride: d.ForbidTimingOverride,
		Version: expected + 1, UpdatedAtMs: codec.Millis(e.At),
	}
	if err := persistCollection(ctx, tx, row, expected); err != nil {
		return none, nil, err
	}

	levels.Collection = collectionOf(d.Collection, row)

	entry := unitsettings.CollectionDefaultsEntry(e, &old, &levels.Collection)
	entry.ObjectID = d.Collection.CollectionID()

	if err := entry.Validate(); err != nil {
		return none, nil, fmt.Errorf("%w: audit entry: %w", unitsettings.ErrInvalid, err)
	}

	return levels, &entry, nil
}

// persistCollection inserts r as the first defaults row of its collection at version 0,
// and replaces the row at expected otherwise. A row that changed under the write gives
// unitsettings.ErrConflict.
func persistCollection(ctx context.Context, tx CollectionTx, r CollectionRow, expected int64) error {
	var (
		ok  bool
		err error
	)

	if expected == 0 {
		ok, err = tx.InsertCollectionDefaults(ctx, r)
	} else {
		ok, err = tx.UpdateCollectionDefaults(ctx, r, expected)
	}

	if err != nil {
		return err
	}

	if !ok {
		return unitsettings.ErrConflict
	}

	return nil
}

// emptyLevels returns the levels of a namespace that never set defaults, with no
// collection.
func emptyLevels(ns namespace.Name) unitsettings.Levels {
	var none identity.Object

	return unitsettings.Levels{Namespace: emptyDefaults(ns), Collection: emptyCollection(none)}
}

// emptyCollection returns the defaults of a collection that never set them.
func emptyCollection(c identity.Object) unitsettings.CollectionDefaults {
	return unitsettings.CollectionDefaults{
		Collection: c, ApplyTiming: "", ForbidTimingOverride: false, Version: 0, UpdatedAt: time.Time{},
	}
}

func collectionOf(c identity.Object, row CollectionRow) unitsettings.CollectionDefaults {
	return unitsettings.CollectionDefaults{
		Collection: c, ApplyTiming: unitsettings.ApplyTiming(row.ApplyTiming),
		ForbidTimingOverride: row.ForbidTimingOverride, Version: row.Version,
		UpdatedAt: codec.FromMillis(row.UpdatedAtMs),
	}
}

// RemovedCollection returns the audit changes for the defaults that the delete of a
// collection removed.
func RemovedCollection(timing string, forbid bool) []audit.Change {
	var none identity.Object

	old := emptyCollection(none)
	old.ApplyTiming, old.ForbidTimingOverride = unitsettings.ApplyTiming(timing), forbid

	return unitsettings.RemovedCollectionDefaults(&old)
}
