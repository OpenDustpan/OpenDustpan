package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/outputsharestore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/settingsstore"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/graph"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

var _ collection.Store = (*Store)(nil)

// CreateCollection implements collection.Store. The fence is checked and the
// audit entry is appended in the same transaction as the insert (ADR 4, ADR 60).
// A collection is an object of grants, so the insert takes the lock of the
// scope @server as the other writers of collections do.
func (s *Store) CreateCollection(
	ctx context.Context, c collection.Collection, fence namespace.Fence, e audit.Entry,
) error {
	return s.inLockedFencedAuditedTx(ctx, fence, e, func(q *db.Queries) error {
		n, err := q.CreateCollection(ctx, db.CreateCollectionParams{
			ID:          c.ID,
			Namespace:   c.Ref.Namespace.String(),
			NameKey:     c.Ref.Name.Key(),
			Name:        c.Ref.Name.String(),
			CreatedAtMs: codec.Millis(c.CreatedAt),
		})
		if err != nil {
			return fmt.Errorf("insert collection: %w", err)
		}

		if n == 0 {
			return collection.ErrAlreadyExists
		}

		return nil
	})
}

// GetCollection implements collection.Store.
func (s *Store) GetCollection(ctx context.Context, ref collection.Ref) (collection.Collection, error) {
	row, err := s.queries.GetCollection(ctx, db.GetCollectionParams{
		Namespace: ref.Namespace.String(),
		NameKey:   ref.Name.Key(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return collection.Collection{}, collection.ErrNotFound
	}

	if err != nil {
		return collection.Collection{}, fmt.Errorf("select collection: %w", err)
	}

	return collectionFromRow(row.ID, row.Namespace, row.Name, row.CreatedAtMs), nil
}

// ListCollections implements collection.Store. A namespace with no collection
// reads as an empty list.
func (s *Store) ListCollections(ctx context.Context, ns namespace.Name) ([]collection.Collection, error) {
	rows, err := s.queries.ListCollections(ctx, ns.String())
	if err != nil {
		return nil, fmt.Errorf("select collections: %w", err)
	}

	out := make([]collection.Collection, 0, len(rows))
	for _, row := range rows {
		out = append(out, collectionFromRow(row.ID, row.Namespace, row.Name, row.CreatedAtMs))
	}

	return out, nil
}

// DeleteCollection implements collection.Store. A collection with a live unit is
// kept. The memberships of its soft-deleted units are removed in the same
// transaction, so a deleted unit does not keep the collection.
func (s *Store) DeleteCollection(
	ctx context.Context, ref collection.Ref, fence namespace.Fence, e audit.Entry,
) error {
	return s.inLockedFencedAuditedTxWith(ctx, fence, &e, func(locked auditlock.Tx) error {
		q := locked.Queries()

		live, err := q.CountLiveCollectionMembers(ctx, db.CountLiveCollectionMembersParams{
			Namespace:     ref.Namespace.String(),
			CollectionKey: ref.Name.Key(),
		})
		if err != nil {
			return fmt.Errorf("count collection units: %w", err)
		}

		if live > 0 {
			return collection.ErrNotEmpty
		}

		id, idErr := collectionID(ctx, q, ref)
		if idErr != nil {
			return idErr
		}

		// The rules name the collection by its stable ID, so the delete of a
		// collection that a rule names is refused, before any row of the
		// collection changes. The administrator deletes the rule first.
		if err := refuseCollectionOfRules(ctx, q, ref, id); err != nil {
			return err
		}

		if revokeErr := s.revokeCollectionGrants(ctx, locked, id, e); revokeErr != nil {
			return revokeErr
		}

		if rowsErr := deleteCollectionOwnRows(ctx, q, &e, ref.Namespace, id); rowsErr != nil {
			return rowsErr
		}

		removed, gateErr := purgeCollectionGate(ctx, q, ref, audit.MaxChanges-len(e.Changes))
		if gateErr != nil {
			return gateErr
		}

		e.Changes = append(e.Changes, removed...)

		return removeCollection(ctx, q, ref)
	})
}

// SetUnitCollection implements collection.Store. The unit is resolved through
// the inventory, so the membership is keyed by the unit ID and survives a rename.
// The expected source collection is compared inside the transaction.
func (s *Store) SetUnitCollection(
	ctx context.Context, m collection.Move, fence namespace.Fence, e audit.Entry,
) error {
	return s.inLockedFencedAuditedTx(ctx, fence, e, func(q *db.Queries) error {
		return setUnitCollection(ctx, q, m, e)
	})
}

// setUnitCollection moves the unit into the collection to, in the caller's
// transaction. It returns ErrCollectionChanged when the unit is no longer in
// from, so a move made on a stale read is refused.
func setUnitCollection(ctx context.Context, q *db.Queries, m collection.Move, e audit.Entry) error {
	unit, from, to := m.Unit, m.From, m.To

	if unit.Namespace != to.Namespace {
		return collection.ErrNotFound
	}

	unitID, err := q.GetInventoryUnit(ctx, db.GetInventoryUnitParams{
		Namespace: unit.Namespace.String(),
		Tool:      unit.Tool,
		Name:      unit.Name,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return collection.ErrUnitNotFound
	}

	if err != nil {
		return fmt.Errorf("select inventory unit: %w", err)
	}

	target, err := q.GetCollection(ctx, db.GetCollectionParams{
		Namespace: to.Namespace.String(),
		NameKey:   to.Name.Key(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return collection.ErrNotFound
	}

	if err != nil {
		return fmt.Errorf("select target collection: %w", err)
	}

	if target.ID != m.ToID {
		return collection.ErrCollectionChanged
	}

	current, err := currentUnitCollection(ctx, q, unitID)
	if err != nil {
		return err
	}

	if current.Key() != from.Key() {
		return collection.ErrCollectionChanged
	}

	if leaveErr := checkLeaveLockedCollection(ctx, q, m); leaveErr != nil {
		return leaveErr
	}

	if joinErr := checkGateJoin(ctx, q, m); joinErr != nil {
		return joinErr
	}

	err = q.UpsertUnitCollection(ctx, db.UpsertUnitCollectionParams{
		UnitID:        unitID,
		Namespace:     unit.Namespace.String(),
		CollectionKey: to.Name.Key(),
		AssignedAtMs:  codec.Millis(e.At),
	})
	if err != nil {
		return fmt.Errorf("upsert unit collection: %w", err)
	}

	return nil
}

// GraphCollections returns the current collections of already authorized
// units, including deleted units until purge. It omits units without a
// matching membership. The caller must check access before this read.
func (s *Store) GraphCollections(ctx context.Context, units []graph.Unit) (map[graph.Unit]collection.Name, error) {
	if len(units) == 0 {
		return map[graph.Unit]collection.Name{}, nil
	}

	data, err := codec.GraphUnits(units)
	if err != nil {
		return nil, err
	}

	rows, err := s.queries.GetGraphCollections(ctx, data)
	if err != nil {
		return nil, fmt.Errorf("read graph collections: %w", err)
	}

	result := codec.NewGraphCollectionSet(units)
	for _, row := range rows {
		unit := graph.Unit{Namespace: namespace.Name(row.Namespace), Tool: row.Tool, ID: row.UnitID}
		if err := result.Add(unit, row.Name, row.NameKey); err != nil {
			return nil, err
		}
	}

	return result.Result(), nil
}

// UnitCollection implements collection.Store. It reads the unit and its
// collection with one statement on the pool, by stable ID when id is nonempty.
func (s *Store) UnitCollection(
	ctx context.Context, unit collection.UnitRef, id string,
) (collection.Ref, error) {
	return unitCollection(ctx, s.queries, unit, id)
}

func unitCollection(
	ctx context.Context, q *db.Queries, unit collection.UnitRef, id string,
) (collection.Ref, error) {
	var unitID, name string
	var valid bool

	if id == "" {
		row, err := q.GetUnitCollectionByName(ctx, db.GetUnitCollectionByNameParams{
			Namespace: unit.Namespace.String(),
			Tool:      unit.Tool,
			Name:      unit.Name,
		})
		if err != nil {
			return collection.Ref{}, unitCollectionQueryError(err)
		}

		unitID, name, valid = row.UnitID, row.CollectionName.String, row.CollectionName.Valid
	} else {
		row, err := q.GetUnitCollectionByID(ctx, db.GetUnitCollectionByIDParams{
			Namespace: unit.Namespace.String(),
			Tool:      unit.Tool,
			UnitID:    id,
		})
		if err != nil {
			return collection.Ref{}, unitCollectionQueryError(err)
		}

		unitID, name, valid = row.UnitID, row.CollectionName.String, row.CollectionName.Valid
	}

	if id != "" && unitID != id {
		return collection.Ref{}, collection.ErrUnitNotFound
	}

	if !valid || name == "" {
		return collection.Ref{}, collection.ErrNoCollection
	}

	return collection.Ref{Namespace: unit.Namespace, Name: collection.Name(name)}, nil
}

func unitCollectionQueryError(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return collection.ErrUnitNotFound
	}

	return fmt.Errorf("select unit collection: %w", err)
}

// ListCollectionUnitIDs implements collection.Store. The collection and its
// members are read in one snapshot.
func (s *Store) ListCollectionUnitIDs(
	ctx context.Context, ref collection.Ref, id string,
) ([]string, error) {
	var ids []string

	err := s.inSnapshotTx(ctx, func(q *db.Queries) error {
		current, err := collectionID(ctx, q, ref)
		if err != nil {
			return err
		}

		// The ID is compared in the transaction that reads the members: a
		// collection created again under the same name has another ID.
		if id == "" || current != id {
			return collection.ErrNotFound
		}

		rows, err := q.ListCollectionUnitIDs(ctx, db.ListCollectionUnitIDsParams{
			Namespace: ref.Namespace.String(),
			NameKey:   ref.Name.Key(),
			ID:        id,
		})
		if err != nil {
			return fmt.Errorf("select collection units: %w", err)
		}

		ids = rows

		return nil
	})
	if err != nil {
		return nil, err
	}

	if ids == nil {
		ids = []string{}
	}

	return ids, nil
}

// currentUnitCollection returns the collection that the unit with unitID is in,
// or the empty name when it has none.
func currentUnitCollection(ctx context.Context, q *db.Queries, unitID string) (collection.Name, error) {
	name, err := q.GetUnitCollection(ctx, unitID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("select unit collection: %w", err)
	default:
		return collection.Name(name), nil
	}
}

// collectionFromRow converts a collections row into a domain collection.
func collectionFromRow(id, ns, name string, createdAtMs int64) collection.Collection {
	return collection.Collection{
		CreatedAt: codec.FromMillis(createdAtMs),
		ID:        id,
		Ref: collection.Ref{
			Namespace: namespace.Name(ns),
			Name:      collection.Name(name),
		},
	}
}

// revokeCollectionGrants ends every current grant on the collection with the
// stable ID id. Each grant gets its own audit entry, in the same transaction
// as the delete, so a deleted collection leaves no grant that a re-created
// name could inherit.
func (s *Store) revokeCollectionGrants(ctx context.Context, locked auditlock.Tx, id string, e audit.Entry) error {
	q := locked.Queries()

	grants, err := q.GrantRefsOnTarget(ctx, collectionTargetPrefix+id)
	if err != nil {
		return fmt.Errorf("list collection grants: %w", err)
	}

	for _, g := range grants {
		ge := e
		ge.Object = access.GrantRowRef(g.ID, g.Subject, g.Role, g.Object)
		ge.ObjectID = g.ID

		if _, err := appendAuditEntry(ctx, locked, ge); err != nil {
			return fmt.Errorf("audit revoke of grant %s: %w", g.ID, err)
		}

		n, err := q.RevokeGrant(ctx, db.RevokeGrantParams{
			RevokedAtMs: nullMillis(codec.Millis(e.At)), RevokedBy: e.Subject, ID: g.ID,
		})
		if err != nil {
			return fmt.Errorf("revoke grant %s: %w", g.ID, err)
		}

		if n == 0 {
			return fmt.Errorf("revoke grant %s: %w", g.ID, access.ErrNotFound)
		}
	}

	return nil
}

// collectionID returns the stable ID of the collection ref in the transaction
// q. It returns collection.ErrNotFound when no such collection exists.
func collectionID(ctx context.Context, q *db.Queries, ref collection.Ref) (string, error) {
	row, err := q.GetCollection(ctx, db.GetCollectionParams{
		Namespace: ref.Namespace.String(),
		NameKey:   ref.Name.Key(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", collection.ErrNotFound
	}

	if err != nil {
		return "", fmt.Errorf("select collection: %w", err)
	}

	return row.ID, nil
}

// removeCollection deletes the memberships and then the row of the collection
// ref, in the transaction q. The caller has checked that no live unit is in
// it.
func removeCollection(ctx context.Context, q *db.Queries, ref collection.Ref) error {
	err := q.DeleteCollectionMembers(ctx, db.DeleteCollectionMembersParams{
		Namespace:     ref.Namespace.String(),
		CollectionKey: ref.Name.Key(),
	})
	if err != nil {
		return fmt.Errorf("delete collection memberships: %w", err)
	}

	n, err := q.DeleteCollection(ctx, db.DeleteCollectionParams{
		Namespace: ref.Namespace.String(),
		NameKey:   ref.Name.Key(),
	})
	if isForeignKeyViolation(err) {
		return collection.ErrNotEmpty
	}

	if err != nil {
		return fmt.Errorf("delete collection: %w", err)
	}

	if n == 0 {
		return collection.ErrNotFound
	}

	return nil
}

// checkLeaveLockedCollection refuses, in the transaction of the move, a move of
// the unit out of a collection that has a manual lock, unless the caller may
// end that lock. The move ends the coverage of the collection lock, so it would
// get around the lock.
//
// Defense in depth: the HTTP handler checks unit:manage before it calls the
// service. This check stays so that a new caller of the service cannot use a
// move to end a manual lock, and it reads the lock in the same transaction as
// the write, so a lock taken after the handler's read still holds.
func checkLeaveLockedCollection(ctx context.Context, q *db.Queries, m collection.Move) error {
	if m.EndsLock || m.From == "" || m.From.Key() == m.To.Name.Key() {
		return nil
	}

	source, err := q.GetCollection(ctx, db.GetCollectionParams{
		Namespace: m.Unit.Namespace.String(),
		NameKey:   m.From.Key(),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("select source collection: %w", err)
	}

	_, err = q.GetManualLock(ctx, db.GetManualLockParams{
		Kind: string(manuallock.KindCollection), ObjectID: source.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("select manual lock of source collection: %w", err)
	}

	return collection.ErrMoveOutOfLockedCollection
}

// deleteCollectionOwnRows removes the manual lock of the collection id, and the
// sharing rules that name it by its stable ID: as producer in its own
// namespace and as consumer by its namespace and ID. A collection made again with
// the same name has a new ID, so it never matches a stale rule. It also removes
// the unit defaults and profile attachments of the collection. The audit entry
// lists the removed rules, defaults and attachments.
func deleteCollectionOwnRows(
	ctx context.Context, q *db.Queries, e *audit.Entry, ns namespace.Name, id string,
) error {
	lockErr := q.DeleteManualLocksOfObject(ctx, db.DeleteManualLocksOfObjectParams{
		Kind: string(manuallock.KindCollection), ObjectID: id,
	})
	if lockErr != nil {
		return fmt.Errorf("delete manual lock of collection: %w", lockErr)
	}

	rows, err := q.DeleteOutputSharingRulesOfCollection(ctx, db.DeleteOutputSharingRulesOfCollectionParams{
		Namespace: ns.String(), CollectionID: id,
	})
	if err != nil {
		return fmt.Errorf("delete sharing rules of the collection: %w", err)
	}

	removed := make([]string, len(rows))
	for i := range rows {
		removed[i] = rows[i].Namespace + "/" + rows[i].ID
	}

	if c, ok := outputsharestore.RemovedChange(removed); ok {
		e.Changes = append(e.Changes, c)
	}

	defaults, err := q.DeleteCollectionDefaults(ctx, id)
	if err != nil {
		return fmt.Errorf("delete unit defaults of the collection: %w", err)
	}

	for _, row := range defaults {
		e.Changes = append(e.Changes, settingsstore.RemovedCollection(row.ApplyTiming, row.ForbidTimingOverride)...)
	}

	return deleteObjectAttachments(ctx, q, e, ns, removedObject{kind: profile.AttachmentCollection, id: id})
}
