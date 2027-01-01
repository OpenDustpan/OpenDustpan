package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/shredcarry"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// shredSwap is one swap that applies the purges and the redactions of the
// installation to the restored rows.
type shredSwap struct {
	tx  pgx.Tx
	q   *db.Queries
	srv serverAuditTx
	at  time.Time
	// restore is empty for a swap that no restore operation started.
	restore backup.RestoreID
}

// append stores e in the scope @server.
func (w shredSwap) append(ctx context.Context, e audit.Entry) error {
	if _, err := appendServerEntry(ctx, w.srv, e); err != nil {
		return fmt.Errorf("append the entry of content that was removed again: %w", err)
	}

	return nil
}

// applyShreds applies the purges and the redactions of the schema
// names.previous to the restored schema names.live, in tx. It reads
// names.previous, so it runs before the drop of that schema.
func applyShreds(ctx context.Context, tx pgx.Tx, srv serverAuditTx, names swapNames) (backup.ShredChanges, error) {
	previous := pgIdent(names.previous)

	// Defense in depth: maintenance mode refuses a redaction and a purge. This
	// lock stays so that a writer that skips it cannot remove content between
	// the read and the commit. It does not rely on maintenance mode.
	lock := "LOCK TABLE " + previous + ".redactions, " + previous + ".tombstones IN SHARE MODE"
	if _, err := statementOf(lock).exec(ctx, tx); err != nil {
		return backup.ShredChanges{}, fmt.Errorf("lock the redactions before the restore: %w", err)
	}

	nowMs, err := storeNow(ctx, srv.q)
	if err != nil {
		return backup.ShredChanges{}, err
	}

	w := shredSwap{tx: tx, q: srv.q, srv: srv, at: codec.FromMillis(nowMs), restore: names.restore}

	return w.apply(ctx, shredcarry.Schemas{Restored: pgIdent(names.live), Before: previous})
}

// checkStagedShreds checks each redaction and each tombstone of a staged
// backup before the swap. A row that is not valid stops the restore.
func checkStagedShreds(ctx context.Context, q db.DBTX, staging string) error {
	if err := shredcarry.CheckStaged(ctx, carryDatabase{tx: q}, pgIdent(staging)); err != nil {
		return fmt.Errorf("staged purges and redactions: %w", err)
	}

	return nil
}

// apply keeps the records of both, then purges each restored unit again that
// was purged after the backup, then redacts each restored item again that was
// redacted after it. The purges come first: a purged unit has no item left to
// redact. It returns the counts.
func (w shredSwap) apply(ctx context.Context, schemas shredcarry.Schemas) (backup.ShredChanges, error) {
	database := carryDatabase{tx: w.tx}

	stopped, err := shredcarry.Keep(ctx, database, schemas)
	if err != nil {
		return backup.ShredChanges{}, err
	}

	for _, record := range stopped {
		entry := record.Entry(w.restore, w.at)
		if appendErr := w.append(ctx, entry); appendErr != nil {
			return backup.ShredChanges{}, appendErr
		}
	}

	units, err := shredcarry.PurgedUnits(ctx, database, schemas)
	if err != nil {
		return backup.ShredChanges{}, err
	}

	for i := range units {
		if purgeErr := w.purge(ctx, &units[i]); purgeErr != nil {
			unit := &units[i].Unit

			return backup.ShredChanges{}, fmt.Errorf("purge %s unit %s again: %w", unit.Tool, unit.ID, purgeErr)
		}
	}

	if keepErr := shredcarry.KeepBlobPurges(ctx, database, schemas); keepErr != nil {
		return backup.ShredChanges{}, keepErr
	}

	items, err := shredcarry.RedactedItems(ctx, database, schemas)
	if err != nil {
		return backup.ShredChanges{}, err
	}

	for i := range items {
		if err := w.redact(ctx, items[i]); err != nil {
			return backup.ShredChanges{}, fmt.Errorf("apply redaction %s again: %w", items[i].ID, err)
		}
	}

	return backup.ShredChanges{
		PurgedUnits: int64(len(units)), RedactedItems: int64(len(items)), StoppedRecords: int64(len(stopped)),
	}, nil
}

// purge removes the restored unit p as its purge did. It writes no second
// tombstone. The blob purge record makes the retention expiry delete the blobs
// that the restore copied.
func (w shredSwap) purge(ctx context.Context, p *shredcarry.Purged) error {
	e := backup.PurgedAgainEntry(w.restore, p.Unit, p.Tombstone, w.at)

	if !p.Deleted {
		if err := w.softDelete(ctx, p, inventory.Deletion{Entry: e, PurgeAfter: w.at}); err != nil {
			return err
		}
	}

	ns := p.Unit.Namespace
	rows := func(q *db.Queries) error {
		if p.Unit.Tool == stack.InventoryTool {
			return purgeStackRows(ctx, q, ns, stack.ID(p.Unit.ID), time.Time{})
		}

		return purgeWorkspaceRows(ctx, q, ns, workspace.ID(p.Unit.ID), time.Time{})
	}

	purge := unitPurge{ns: ns, unit: purgedUnit{tool: p.Unit.Tool, id: p.Unit.ID}, rows: rows}
	if err := purgeUnitRows(ctx, w.q, purge, &e); err != nil {
		return err
	}

	return w.append(ctx, e)
}

// softDelete deletes the restored unit p, which the backup holds live, because
// the purge of the rows accepts only a deleted unit. It asks no lock and no
// running update: the unit is gone already.
func (w shredSwap) softDelete(ctx context.Context, p *shredcarry.Purged, d inventory.Deletion) error {
	if p.Unit.Tool == stack.InventoryTool {
		ref := stack.Ref{Namespace: p.Unit.Namespace, Project: stack.ProjectName(p.Project), Stack: stack.Name(p.Name)}

		return softDeleteStack(ctx, w.q, ref, p.Unit.ID, d)
	}

	n, err := w.q.SoftDeleteWorkspace(ctx, db.SoftDeleteWorkspaceParams{
		DeletedAtMs: pgtype.Int8{Int64: d.Entry.At.UnixMilli(), Valid: true}, ID: p.Unit.ID,
	})
	if err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}

	if n == 0 {
		return workspace.ErrNotFound
	}

	ref := workspace.Ref{Namespace: p.Unit.Namespace, Name: workspace.Name(p.Name)}

	return moveWorkspaceInventoryToDeleted(ctx, w.q, ref, p.Unit.ID, d)
}

// redact applies one redaction to the restored item.
func (w shredSwap) redact(ctx context.Context, item shredcarry.Redacted) error {
	row, err := w.q.GetRedaction(ctx, db.GetRedactionParams{ID: string(item.ID), Namespace: item.Namespace.String()})
	if err != nil {
		return fmt.Errorf("select redaction: %w", err)
	}

	r, err := jobstore.FromRedactionRow(jobstore.RedactionRow(row), nil)
	if err != nil {
		return err
	}

	redactTx := &restoreJobTx{
		q: w.q, locked: auditlock.Tx{}, tx: w.tx, attempt: nil, starts: nil, logger: nil, open: w.srv.open,
	}
	if err := shredcarry.RedactAgain(ctx, redactTx, r); err != nil {
		return err
	}

	return w.append(ctx, backup.RedactedAgainEntry(w.restore, r, w.at))
}
