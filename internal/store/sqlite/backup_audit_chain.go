package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// checkStagedAuditChain checks the hash chain of each scope of the audit log
// of a staged backup before the swap. It walks each scope with the walk of
// the chain check (see checkScope): each hash must match the fields of its
// row and the previous hash, each link must name the hash of the entry
// before it, and the sequences must have no gap. A changed field, a changed
// hash, a broken link and a removed row each fail the walk. The record of
// the chain comes from the staged log (see audit.RestoredChainRecord),
// because a backup does not carry the record. It returns backup.ErrCorrupt
// for a scope that fails, and backup.ErrExportRead when a read fails.
//
// Defense in depth: the server checks the chain again after the swap and on
// each check run. This check stays so that a backup with a changed audit
// log is refused before the swap and no row changes.
func checkStagedAuditChain(ctx context.Context, conn *sql.DB) error {
	q := db.New(conn)

	rec, err := stagedChainRecord(ctx, q)
	if err != nil {
		return err
	}

	scopes, err := stagedAuditScopes(ctx, conn)
	if err != nil {
		return err
	}

	for _, ns := range scopes {
		result, err := checkScope(ctx, q, ns, rec, (*audit.ChainWalk).FinishRestored)
		if errors.Is(err, audit.ErrInvalidOrigin) {
			return fmt.Errorf("staged audit log of scope %q: %w", ns, backup.ErrCorrupt)
		}

		if err != nil {
			return fmt.Errorf("read staged audit log: %w", backup.ErrExportRead)
		}

		if !result.Valid {
			return fmt.Errorf("staged audit chain of scope %q fails at sequence %d: %w",
				ns, result.BadSequence, backup.ErrCorrupt)
		}
	}

	return nil
}

// stagedChainRecord reads the newest change of the chain in the staged log
// and answers the record that it implies (see audit.RestoredChainRecord).
func stagedChainRecord(ctx context.Context, q *db.Queries) (audit.ChainRecord, error) {
	row, err := q.LastAuditEntryOfAction(ctx, db.LastAuditEntryOfActionParams{
		Namespace: audit.ServerScope.String(),
		Action:    audit.ActionSetChain,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return audit.RestoredChainRecord(nil), nil
	}

	if err != nil {
		return audit.ChainRecord{}, fmt.Errorf("read staged audit chain change: %w", backup.ErrExportRead)
	}

	set, err := fromAuditRow(&row)
	if err != nil {
		return audit.ChainRecord{}, fmt.Errorf("staged audit chain change: %w", backup.ErrCorrupt)
	}

	return audit.RestoredChainRecord(&set), nil
}

// stagedAuditScopes answers each scope of the staged audit log, in name
// order.
func stagedAuditScopes(ctx context.Context, conn *sql.DB) ([]namespace.Name, error) {
	rows, err := statementOf(`SELECT DISTINCT namespace FROM audit_entries ORDER BY namespace`).query(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("read staged audit scopes: %w", backup.ErrExportRead)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	var scopes []namespace.Name

	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("read staged audit scopes: %w", backup.ErrExportRead)
		}

		scopes = append(scopes, namespace.Name(name))
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read staged audit scopes: %w", backup.ErrExportRead)
	}

	return scopes, nil
}
