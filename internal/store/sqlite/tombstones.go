package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// AppendTombstone stores the tombstone t with one pending shred row for the
// live blob store and one for each name in targets, in one fenced transaction.
// A unit that has a tombstone keeps the first one: the call answers
// history.ErrPurged with the stored record.
func (s *Store) AppendTombstone(
	ctx context.Context, t history.Tombstone, targets []string, fence namespace.Fence,
) (history.Tombstone, error) {
	if err := jobstore.CheckNewTombstone(t, targets, fence); err != nil {
		return history.Tombstone{}, err
	}

	t.Targets = jobstore.PendingTargets(targets, t.At)

	s.mu.RLock()
	defer s.mu.RUnlock()

	var stored history.Tombstone

	err := s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		var insertErr error

		stored, insertErr = insertTombstone(ctx, q, t)

		return insertErr
	})
	if errors.Is(err, history.ErrPurged) {
		return stored, err
	}

	if err != nil {
		return history.Tombstone{}, err
	}

	return stored, nil
}

// insertTombstone stores t and its shred targets in the transaction of q. When
// the unit of t has a tombstone, it stores nothing and returns that record with
// history.ErrPurged. A record that a restore stopped does not count: t takes its
// place.
func insertTombstone(ctx context.Context, q *db.Queries, t history.Tombstone) (history.Tombstone, error) {
	row, err := jobstore.ToTombstoneRow(t)
	if err != nil {
		return history.Tombstone{}, err
	}

	err = q.DeleteStoppedTombstone(ctx, db.DeleteStoppedTombstoneParams{
		Namespace: row.Namespace, Tool: row.Tool, UnitID: row.UnitID,
	})
	if err != nil {
		return history.Tombstone{}, fmt.Errorf("delete the stopped tombstone: %w", err)
	}

	n, err := q.InsertTombstone(ctx, db.InsertTombstoneParams{
		ID: row.ID, Tool: row.Tool, UnitID: row.UnitID, ActorSubject: row.ActorSubject, ActorTokenID: row.ActorTokenID,
		ActorJobID: row.ActorJobID, AuditHash: row.AuditHash, ItemKeyIds: row.ItemKeyIDs, Prefixes: row.Prefixes,
		PurgedAtMs: row.PurgedAtMs, Namespace: row.Namespace,
	})
	if err != nil {
		return history.Tombstone{}, fmt.Errorf("insert tombstone: %w", err)
	}

	if n == 0 {
		existing, findErr := tombstoneOf(ctx, q, t.Unit)
		if findErr != nil {
			return history.Tombstone{}, fmt.Errorf(
				"insert tombstone: the unit has no tombstone and the ID is taken: %w",
				findErr,
			)
		}

		return existing, history.ErrPurged
	}

	for i := range t.Targets {
		err := q.InsertTombstoneTarget(ctx, db.InsertTombstoneTargetParams{
			TombstoneID: row.ID, Ordinal: int64(i), Kind: jobstore.TargetKind(t.Targets[i].Target),
			Ref: t.Targets[i].Target,
		})
		if err != nil {
			return history.Tombstone{}, fmt.Errorf("insert shred target of a tombstone: %w", err)
		}
	}

	return t, nil
}

// recordPurge writes the tombstone of the unit u of the namespace ns in the
// transaction of its purge. e is the stored audit entry of the purge. The
// tombstone names the live blob store and each backup target that a backup of
// this installation used.
func recordPurge(ctx context.Context, q *db.Queries, ns namespace.Name, u purgedUnit, e audit.Entry) error {
	nsID, found, err := namespaceID(ctx, q, ns)
	if err != nil {
		return err
	}

	if !found {
		return fmt.Errorf("record the purge: %w", namespace.ErrNotFound)
	}

	t, err := jobstore.NewTombstone(namespace.ID(nsID), history.Unit{Namespace: ns, Tool: u.tool, ID: u.id}, e)
	if err != nil {
		return fmt.Errorf("record the purge: %w", err)
	}

	targets, err := q.ListBackupTargets(ctx)
	if err != nil {
		return fmt.Errorf("list the backup targets: %w", err)
	}

	fence := namespace.Fence{Namespace: ns, FailoverVersion: 0}
	if err := jobstore.CheckNewTombstone(t, targets, fence); err != nil {
		return fmt.Errorf("record the purge: %w", err)
	}

	t.Targets = jobstore.PendingTargets(targets, t.At)

	// A unit keeps its first tombstone. It has one already only when an edit
	// of the database brought a purged unit back, and that must not stop the
	// purge.
	if _, err := insertTombstone(ctx, q, t); err != nil && !errors.Is(err, history.ErrPurged) {
		return fmt.Errorf("record the purge: %w", err)
	}

	return nil
}

// TombstoneOf returns the tombstone of unit with its shred targets, or
// history.ErrTombstoneNotFound.
func (s *Store) TombstoneOf(ctx context.Context, unit history.Unit) (history.Tombstone, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out history.Tombstone

	err := s.inReadTx(ctx, func(q *db.Queries) error {
		got, findErr := tombstoneOf(ctx, q, unit)
		out = got

		return findErr
	})
	if err != nil {
		return history.Tombstone{}, err
	}

	return out, nil
}

func tombstoneOf(ctx context.Context, q *db.Queries, unit history.Unit) (history.Tombstone, error) {
	row, err := q.GetTombstoneOfUnit(ctx, db.GetTombstoneOfUnitParams{
		Namespace: unit.Namespace.String(), Tool: unit.Tool, UnitID: unit.ID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return history.Tombstone{}, history.ErrTombstoneNotFound
	}

	if err != nil {
		return history.Tombstone{}, fmt.Errorf("select tombstone of unit: %w", err)
	}

	rows, err := q.ListTombstoneTargets(ctx, row.ID)
	if err != nil {
		return history.Tombstone{}, fmt.Errorf("select shred targets of a tombstone: %w", err)
	}

	targets := make([]history.ShredTarget, 0, len(rows))

	for i := range rows {
		target, convErr := jobstore.FromTombstoneTargetRow(jobstore.TombstoneTargetRow{
			Ordinal: rows[i].Ordinal, Ref: rows[i].Ref, State: rows[i].State, DoneAtMs: rows[i].DoneAtMs,
			Attempts: rows[i].Attempts, LastTryAtMs: rows[i].LastTryAtMs, LastError: rows[i].LastError,
		})
		if convErr != nil {
			return history.Tombstone{}, convErr
		}

		targets = append(targets, target)
	}

	return jobstore.FromTombstoneRow(jobstore.TombstoneRow{
		ID: row.ID, Namespace: row.Namespace, Tool: row.Tool, UnitID: row.UnitID, ActorSubject: row.ActorSubject,
		ActorTokenID: row.ActorTokenID, ActorJobID: row.ActorJobID, AuditHash: row.AuditHash,
		ItemKeyIDs: row.ItemKeyIds, Prefixes: row.Prefixes, PurgedAtMs: row.PurgedAtMs,
	}, targets)
}
