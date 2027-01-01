package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/filesetstore"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// FileSets returns the store of the file sets of the units. Each write checks
// the fence of its namespace in its transaction.
func (s *Store) FileSets() *filesetstore.Store {
	return filesetstore.New(fileSetRunner{jobs: jobRunner{s: s}})
}

// errFileSetTx reports a transaction of another type than the job stores open.
var errFileSetTx = errors.New("the transaction does not hold file sets")

// fileSetRunner opens the transactions of the file sets. They are those of the
// job stores, because both make item keys and redactions.
type fileSetRunner struct {
	jobs jobRunner
}

var (
	_ filesetstore.Runner = fileSetRunner{jobs: jobRunner{s: nil}}
	_ filesetstore.Tx     = (*jobTx)(nil)
)

// Write implements filesetstore.Runner.
func (r fileSetRunner) Write(ctx context.Context, fence namespace.Fence, fn func(filesetstore.Tx) error) error {
	return r.jobs.Write(ctx, fence, inFileSetTx(fn))
}

// Read implements filesetstore.Runner.
func (r fileSetRunner) Read(ctx context.Context, fn func(filesetstore.Tx) error) error {
	return r.jobs.Read(ctx, inFileSetTx(fn))
}

func inFileSetTx(fn func(filesetstore.Tx) error) func(jobstore.Tx) error {
	return func(tx jobstore.Tx) error {
		t, ok := tx.(*jobTx)
		if !ok {
			return errFileSetTx
		}

		return fn(t)
	}
}

// LiveUnit implements filesetstore.Tx.
func (t *jobTx) LiveUnit(ctx context.Context, u history.Unit) (bool, error) {
	n, err := t.q.CountLiveInventoryUnit(ctx, db.CountLiveInventoryUnitParams{
		Namespace: u.Namespace.String(), Tool: u.Tool, UnitID: u.ID,
	})
	if err != nil {
		return false, fmt.Errorf("select unit of file set: %w", err)
	}

	return n > 0, nil
}

// FileSet implements filesetstore.Tx.
func (t *jobTx) FileSet(ctx context.Context, item history.ItemRef) (filesetstore.Row, bool, error) {
	row, err := t.q.GetFileSet(ctx, db.GetFileSetParams{
		Namespace: item.Unit.Namespace.String(), Tool: item.Unit.Tool, UnitID: item.Unit.ID, Item: item.Item,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return filesetstore.Row(row), false, nil
	}

	if err != nil {
		return filesetstore.Row(row), false, fmt.Errorf("select file set: %w", err)
	}

	return filesetstore.Row(row), true, nil
}

// InsertFileSet implements filesetstore.Tx.
func (t *jobTx) InsertFileSet(ctx context.Context, r *filesetstore.Row) error {
	n, err := t.q.InsertFileSet(ctx, db.InsertFileSetParams{
		Namespace: r.Namespace, Tool: r.Tool, UnitID: r.UnitID, Item: r.Item, Manifest: r.Manifest,
		TarSize: r.TarSize, ItemKeyID: r.ItemKeyID, CreatedBy: r.CreatedBy,
		CreatedAtMs: r.CreatedAtMs,
	})
	if err != nil {
		return fmt.Errorf("insert file set: %w", err)
	}

	if n != 1 {
		return fmt.Errorf("%w: inserted %d file sets, want one", filesetstore.ErrCorrupt, n)
	}

	return nil
}

// CommitFileSet implements filesetstore.Tx.
func (t *jobTx) CommitFileSet(ctx context.Context, r *filesetstore.Row) (int64, error) {
	n, err := t.q.CommitFileSet(ctx, db.CommitFileSetParams{
		TarBlob: r.TarBlob, StoredSize: r.StoredSize, StoredMd5: r.StoredMd5,
		Namespace: r.Namespace, Tool: r.Tool, UnitID: r.UnitID, Item: r.Item,
	})
	if err != nil {
		return 0, fmt.Errorf("commit file set: %w", err)
	}

	return n, nil
}

// MarkFileSet implements filesetstore.Tx.
func (t *jobTx) MarkFileSet(ctx context.Context, r *filesetstore.Row) (int64, error) {
	n, err := t.q.MarkFileSetRedacted(ctx, db.MarkFileSetRedactedParams{
		RedactedAtMs: r.RedactedAtMs, Namespace: r.Namespace, Tool: r.Tool, UnitID: r.UnitID, Item: r.Item,
	})
	if err != nil {
		return 0, fmt.Errorf("mark file set redacted: %w", err)
	}

	return n, nil
}

// deleteFileSets deletes the file sets of a unit, for its purge. The purge of
// the blobs deletes their tar files.
func deleteFileSets(ctx context.Context, q *db.Queries, ns namespace.Name, u purgedUnit) error {
	err := q.DeleteFileSetsOfUnit(
		ctx,
		db.DeleteFileSetsOfUnitParams{Tool: u.tool, UnitID: u.id, Namespace: ns.String()},
	)
	if err != nil {
		return fmt.Errorf("delete file sets of unit: %w", err)
	}

	return nil
}

// NextUnredacted implements filesetstore.Tx.
func (t *jobTx) NextUnredacted(ctx context.Context, u history.Unit, after string) (filesetstore.Row, bool, error) {
	row, err := t.q.NextUnredactedFileSet(ctx, db.NextUnredactedFileSetParams{
		Namespace: u.Namespace.String(), Tool: u.Tool, UnitID: u.ID, AfterItem: after,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return filesetstore.Row(row), false, nil
	}

	if err != nil {
		return filesetstore.Row(row), false, fmt.Errorf("select next file set: %w", err)
	}

	return filesetstore.Row(row), true, nil
}
