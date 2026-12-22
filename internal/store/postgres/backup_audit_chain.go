package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// stagedAuditColumns are the columns of audit_entries in the order of
// db.AuditEntry.
const stagedAuditColumns = "namespace, sequence, subject, idp_subject, token_id, action, object, version, " +
	"value_path, at_ms, source_ip, user_agent, channel, agent_run, agent_session, args_digest, break_glass, " +
	"delegation_id, secret_stage, tool, kind, outcome, request_id, prev_hash, hash, value_count, changes, " +
	"object_id, fence_version, reason, principal_kind, job_id, subject_name, subject_namespace"

// checkStagedAuditChain checks the hash chain of each scope of the audit log
// of the staging schema before the swap. It walks each scope with the walk
// of the chain check (see checkScope): each hash must match the fields of
// its row and the previous hash, each link must name the hash of the entry
// before it, and the sequences must have no gap. A changed field, a changed
// hash, a broken link and a removed row each fail the walk. The record of
// the chain comes from the staged log (see audit.RestoredChainRecord),
// because a backup does not carry the record. It returns backup.ErrCorrupt
// for a scope that fails, and backup.ErrExportRead when a read fails.
//
// Defense in depth: the server checks the chain again after the swap and on
// each check run. This check stays so that a backup with a changed audit
// log is refused before the swap and no row changes.
func checkStagedAuditChain(ctx context.Context, q pgQuerier, staging string) error {
	// Defense in depth: checkStaged checks the name first; this check stays
	// so that a new caller cannot put another name into the queries.
	if err := checkStagingIdent(staging); err != nil {
		return err
	}

	r := stagedChainReader{q: q, table: stagingTable(staging, "audit_entries")}

	rec, err := r.chainRecord(ctx)
	if err != nil {
		return err
	}

	scopes, err := r.scopes(ctx)
	if err != nil {
		return err
	}

	for _, ns := range scopes {
		result, err := checkScope(ctx, r, ns, rec, (*audit.ChainWalk).FinishRestored)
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

// stagedChainReader is the chainReader of the audit log of a staging
// schema. table is the quoted name of the staged audit_entries table.
type stagedChainReader struct {
	q     pgQuerier
	table string
}

// MinAuditSequence answers the lowest sequence of scope, or 1 when it
// has no entry.
func (r stagedChainReader) MinAuditSequence(ctx context.Context, scope string) (int64, error) {
	var lowest int64

	err := statementOf("SELECT CAST(COALESCE(MIN(sequence), 1) AS BIGINT) FROM "+r.table+
		" WHERE namespace = $1").queryRow(ctx, r.q, scope).Scan(&lowest)
	if err != nil {
		return 0, fmt.Errorf("select staged lowest audit sequence: %w", err)
	}

	return lowest, nil
}

// LastAuditChainStartSequence answers the sequence of the last start entry
// of scope, or 0 when there is none.
func (r stagedChainReader) LastAuditChainStartSequence(ctx context.Context, scope string) (int64, error) {
	var start int64

	err := statementOf("SELECT CAST(COALESCE(MAX(sequence), 0) AS BIGINT) FROM "+r.table+
		" WHERE namespace = $1 AND action = $2 AND sequence >= 1").
		queryRow(ctx, r.q, scope, audit.ActionStartChain).Scan(&start)
	if err != nil {
		return 0, fmt.Errorf("select staged audit chain start: %w", err)
	}

	return start, nil
}

// ListAuditChainPage answers one page of the entries of a namespace after a
// sequence, oldest first.
func (r stagedChainReader) ListAuditChainPage(
	ctx context.Context, arg db.ListAuditChainPageParams,
) ([]db.AuditEntry, error) {
	rows, err := statementOf("SELECT "+stagedAuditColumns+" FROM "+r.table+
		" WHERE namespace = $1 AND sequence > $2 ORDER BY sequence ASC LIMIT $3").
		query(ctx, r.q, arg.Namespace, arg.Sequence, arg.Limit)
	if err != nil {
		return nil, err
	}

	defer rows.Close()

	var items []db.AuditEntry

	for rows.Next() {
		item, err := scanStagedAuditRow(rows)
		if err != nil {
			return nil, err
		}

		items = append(items, item)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read staged audit page: %w", err)
	}

	return items, nil
}

// chainRecord reads the newest change of the chain in the staged log and
// answers the record that it implies (see audit.RestoredChainRecord).
func (r stagedChainReader) chainRecord(ctx context.Context) (audit.ChainRecord, error) {
	rows, err := statementOf("SELECT "+stagedAuditColumns+" FROM "+r.table+
		" WHERE namespace = $1 AND action = $2 ORDER BY sequence DESC LIMIT 1").
		query(ctx, r.q, audit.ServerScope.String(), audit.ActionSetChain)
	if err != nil {
		return audit.ChainRecord{}, fmt.Errorf("read staged audit chain change: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	if !rows.Next() {
		if rows.Err() != nil {
			return audit.ChainRecord{}, fmt.Errorf("read staged audit chain change: %w", backup.ErrExportRead)
		}

		return audit.RestoredChainRecord(nil), nil
	}

	row, err := scanStagedAuditRow(rows)
	if err != nil {
		return audit.ChainRecord{}, fmt.Errorf("read staged audit chain change: %w", backup.ErrExportRead)
	}

	set, err := fromAuditRow(&row)
	if err != nil {
		return audit.ChainRecord{}, fmt.Errorf("staged audit chain change: %w", backup.ErrCorrupt)
	}

	return audit.RestoredChainRecord(&set), nil
}

// scopes answers each scope of the staged audit log, in name order.
func (r stagedChainReader) scopes(ctx context.Context) ([]namespace.Name, error) {
	rows, err := statementOf("SELECT DISTINCT namespace FROM "+r.table+" ORDER BY namespace").query(ctx, r.q)
	if err != nil {
		return nil, fmt.Errorf("read staged audit scopes: %w", backup.ErrExportRead)
	}

	defer rows.Close()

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

// scanStagedAuditRow scans one row of stagedAuditColumns.
func scanStagedAuditRow(rows pgx.Rows) (db.AuditEntry, error) {
	var i db.AuditEntry

	err := rows.Scan(
		&i.Namespace, &i.Sequence, &i.Subject, &i.IdpSubject, &i.TokenID, &i.Action, &i.Object,
		&i.Version, &i.ValuePath, &i.AtMs, &i.SourceIp, &i.UserAgent, &i.Channel, &i.AgentRun,
		&i.AgentSession, &i.ArgsDigest, &i.BreakGlass, &i.DelegationID, &i.SecretStage, &i.Tool,
		&i.Kind, &i.Outcome, &i.RequestID, &i.PrevHash, &i.Hash, &i.ValueCount, &i.Changes,
		&i.ObjectID, &i.FenceVersion, &i.Reason, &i.PrincipalKind, &i.JobID,
		&i.SubjectName, &i.SubjectNamespace,
	)
	if err != nil {
		return db.AuditEntry{}, fmt.Errorf("scan staged audit row: %w", err)
	}

	return i, nil
}
