package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/snapshotstore"
	"opendustpan.org/opendustpan/pkg/namespace"
	portsource "opendustpan.org/opendustpan/pkg/source"
)

// SourceSnapshots returns the store of the source snapshots. Each write checks
// the fence of its namespace in its transaction.
func (s *Store) SourceSnapshots() SourceSnapshotStore {
	return SourceSnapshotStore{s: s}
}

// SourceSnapshotStore is source.Store and source.SweepStore over the database of a Store.
type SourceSnapshotStore struct {
	s *Store
}

var (
	_ source.Store      = SourceSnapshotStore{s: nil}
	_ source.SweepStore = SourceSnapshotStore{s: nil}
)

// Begin implements source.Store.
func (x SourceSnapshotStore) Begin(
	ctx context.Context, r source.Request, job string, fence namespace.Fence,
) (source.Snapshot, bool, error) {
	var (
		snapshot source.Snapshot
		created  bool
	)

	err := x.write(ctx, fence, func(tx snapshotstore.Tx) error {
		var err error

		snapshot, created, err = snapshotstore.Begin(ctx, tx, &r, job, fence)

		return err
	})
	if err != nil {
		var none source.Snapshot

		return none, false, err
	}

	return snapshot, created, nil
}

// Complete implements source.Store.
func (x SourceSnapshotStore) Complete(ctx context.Context, id string, p source.Pack, fence namespace.Fence) error {
	return x.write(ctx, fence, func(tx snapshotstore.Tx) error {
		return snapshotstore.Complete(ctx, tx, id, p, fence)
	})
}

// Fail implements source.Store.
func (x SourceSnapshotStore) Fail(ctx context.Context, id, reason string, fence namespace.Fence) error {
	return x.write(ctx, fence, func(tx snapshotstore.Tx) error {
		return snapshotstore.Fail(ctx, tx, id, reason, fence)
	})
}

// Retire implements source.SweepStore.
func (x SourceSnapshotStore) Retire(
	ctx context.Context, id string, before time.Time, fence namespace.Fence,
) error {
	return x.write(ctx, fence, func(tx snapshotstore.Tx) error {
		return snapshotstore.Retire(ctx, tx, id, before, fence)
	})
}

// Delete implements source.SweepStore.
func (x SourceSnapshotStore) Delete(ctx context.Context, id string, fence namespace.Fence) error {
	return x.write(ctx, fence, func(tx snapshotstore.Tx) error {
		return snapshotstore.Delete(ctx, tx, id, fence)
	})
}

// Get implements source.Store.
func (x SourceSnapshotStore) Get(ctx context.Context, ns namespace.Name, id string) (source.Snapshot, error) {
	var none source.Snapshot

	if !snapshotstore.ValidLookup(ns, id) {
		return none, source.ErrNotFound
	}

	stored, err := x.s.queries.GetSourceSnapshot(ctx, db.GetSourceSnapshotParams{Namespace: ns.String(), ID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, source.ErrNotFound
	}

	if err != nil {
		return none, fmt.Errorf("select source snapshot: %w", err)
	}

	row := snapshotstore.Row(stored)

	return snapshotstore.Decode(&row)
}

// OfJob implements source.Store.
func (x SourceSnapshotStore) OfJob(ctx context.Context, ns namespace.Name, job string) (source.Snapshot, error) {
	var none source.Snapshot

	if !snapshotstore.ValidJobLookup(ns, job) {
		return none, source.ErrNotFound
	}

	stored, err := x.s.queries.GetSourceSnapshotOfJob(ctx, db.GetSourceSnapshotOfJobParams{
		Namespace: ns.String(), JobID: job,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return none, source.ErrNotFound
	}

	if err != nil {
		return none, fmt.Errorf("select source snapshot of job: %w", err)
	}

	row := snapshotstore.Row(stored)

	return snapshotstore.Decode(&row)
}

// Exists implements source.SweepStore.
func (x SourceSnapshotStore) Exists(ctx context.Context, id string) (bool, error) {
	if !source.ValidID(id) {
		return false, fmt.Errorf("%w: the ID of a snapshot is not valid", portsource.ErrInvalid)
	}

	found, err := x.s.queries.HasSourceSnapshot(ctx, id)
	if err != nil {
		return false, fmt.Errorf("select the record of a source snapshot: %w", err)
	}

	return found, nil
}

// Expired implements source.SweepStore.
func (x SourceSnapshotStore) Expired(
	ctx context.Context, t time.Time, after string, limit int,
) ([]source.Expired, error) {
	if after != "" && !source.ValidID(after) {
		return nil, fmt.Errorf("%w: a page starts after the ID of a snapshot", portsource.ErrInvalid)
	}

	if limit < 1 || limit > source.MaxExpired {
		return nil, fmt.Errorf("%w: a page has 1 to %d snapshots", portsource.ErrInvalid, source.MaxExpired)
	}

	rows, err := x.s.queries.ListExpiredSourceSnapshots(ctx, db.ListExpiredSourceSnapshotsParams{
		BeforeMs: t.UnixMilli(), AfterID: after, PageLimit: int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("list expired source snapshots: %w", err)
	}

	list := make([]source.Expired, 0, len(rows))
	for _, row := range rows {
		list = append(list, source.Expired{
			ID: row.ID, NamespaceID: namespace.ID(row.NamespaceID), Namespace: namespace.Name(row.Namespace),
		})
	}

	return list, nil
}

// write runs fn in one transaction that checked the fence.
func (x SourceSnapshotStore) write(
	ctx context.Context, fence namespace.Fence, fn func(tx snapshotstore.Tx) error,
) error {
	return x.s.inFencedTx(ctx, fence, func(q *db.Queries) error {
		return fn(sourceSnapshotTx{q: q})
	})
}

// sourceSnapshotTx is snapshotstore.Tx over the queries of one transaction. Each
// read of a row locks it (FOR UPDATE).
type sourceSnapshotTx struct {
	q *db.Queries
}

var _ snapshotstore.Tx = sourceSnapshotTx{q: nil}

// NowMs implements snapshotstore.Tx.
func (x sourceSnapshotTx) NowMs(ctx context.Context) (int64, error) {
	return storeNow(ctx, x.q)
}

// Live implements snapshotstore.Tx.
func (x sourceSnapshotTx) Live(
	ctx context.Context, ns namespace.Name, key string,
) (snapshotstore.Row, bool, error) {
	id, err := x.q.LockLiveSourceSnapshot(ctx, db.LockLiveSourceSnapshotParams{
		Namespace: ns.String(), SnapshotKey: key,
	})

	return x.locked(ctx, ns, id, err)
}

// Row implements snapshotstore.Tx.
func (x sourceSnapshotTx) Row(ctx context.Context, ns namespace.Name, id string) (snapshotstore.Row, bool, error) {
	id, err := x.q.LockSourceSnapshot(ctx, db.LockSourceSnapshotParams{Namespace: ns.String(), ID: id})

	return x.locked(ctx, ns, id, err)
}

// Insert implements snapshotstore.Tx.
func (x sourceSnapshotTx) Insert(ctx context.Context, r *snapshotstore.Row) (bool, error) {
	n, err := x.q.InsertSourceSnapshot(ctx, db.InsertSourceSnapshotParams{
		ID: r.ID, Namespace: r.Namespace, SnapshotKey: r.SnapshotKey, Request: r.Request, CreatedAtMs: r.CreatedAtMs,
	})
	if err != nil {
		return false, fmt.Errorf("insert source snapshot: %w", err)
	}

	return n == 1, nil
}

// Link implements snapshotstore.Tx.
func (x sourceSnapshotTx) Link(ctx context.Context, id, job string, atMs int64) error {
	err := x.q.LinkSourceSnapshotJob(ctx, db.LinkSourceSnapshotJobParams{
		SnapshotID: id, JobID: job, LinkedAtMs: atMs,
	})
	if err != nil {
		return fmt.Errorf("link source snapshot to job: %w", err)
	}

	return nil
}

// Move implements snapshotstore.Tx.
func (x sourceSnapshotTx) Move(ctx context.Context, r *snapshotstore.Row, from string) error {
	n, err := x.q.MoveSourceSnapshot(ctx, db.MoveSourceSnapshotParams{
		State: r.State, PackBlob: r.PackBlob, PackSha256: r.PackSha256, PackSize: r.PackSize, Reason: r.Reason,
		EndedAtMs: r.EndedAtMs, ID: r.ID, FromState: from,
	})
	if err != nil {
		return fmt.Errorf("move source snapshot: %w", err)
	}

	if n != 1 {
		return source.ErrConflict
	}

	return nil
}

// InUse implements snapshotstore.Tx.
func (x sourceSnapshotTx) InUse(ctx context.Context, id string, beforeMs int64) (bool, error) {
	used, err := x.q.IsSourceSnapshotInUse(ctx, db.IsSourceSnapshotInUseParams{
		SnapshotID: id, BeforeMs: beforeMs,
	})
	if err != nil {
		return false, fmt.Errorf("select the open jobs of a source snapshot: %w", err)
	}

	return used, nil
}

// Delete implements snapshotstore.Tx.
func (x sourceSnapshotTx) Delete(ctx context.Context, id string) error {
	if err := x.q.DeleteSourceSnapshotJobs(ctx, id); err != nil {
		return fmt.Errorf("delete the job links of a source snapshot: %w", err)
	}

	if err := x.q.DeleteSourceSnapshot(ctx, id); err != nil {
		return fmt.Errorf("delete source snapshot: %w", err)
	}

	return nil
}

// locked reads the row id after a statement locked it with the result err. It locks
// the operation of the fetch too. The last statement sees everything that committed
// while the locks waited.
func (x sourceSnapshotTx) locked(
	ctx context.Context, ns namespace.Name, id string, err error,
) (snapshotstore.Row, bool, error) {
	var none snapshotstore.Row

	if errors.Is(err, pgx.ErrNoRows) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("lock source snapshot: %w", err)
	}

	if _, err = x.q.LockSourceSnapshotFetch(ctx, id); err != nil {
		return none, false, fmt.Errorf("lock the fetch of a source snapshot: %w", err)
	}

	row, err := x.q.GetSourceSnapshot(ctx, db.GetSourceSnapshotParams{Namespace: ns.String(), ID: id})
	if err != nil {
		return none, false, fmt.Errorf("select source snapshot: %w", err)
	}

	return snapshotstore.Row(row), true, nil
}
