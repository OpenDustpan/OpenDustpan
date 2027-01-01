package postgres

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
)

// Column names that the change holds share with other tables.
const (
	pgColCause = "cause"
	pgColPhase = "phase"
)

// changeHoldTable is the name of the table of the change holds.
const changeHoldTable = "change_holds"

// changeHoldColumns returns the columns of the change holds for a backup and for
// the merge of a restore.
func changeHoldColumns() []string {
	return []string{
		pgColUnitID,
		pgColCause,
		pgColJobID,
		pgColPhase,
		pgColNamespaceID,
		pgColTool,
		pgColOperationID,
		pgColClaimToken,
		pgColStartedAtMs,
		"opened_at_ms",
		"open_code",
		pgColEndedAtMs,
		"end_kind",
		"ended_by",
		pgColEndReason,
		"state_stored",
		"state_refused",
		"base_state_version_id",
		"accepted_outcome",
	}
}

// checkStagedJobsAndHolds checks the job rows of a staged backup, then its change
// holds.
func checkStagedJobsAndHolds(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagedJobs(ctx, pool, staging); err != nil {
		return err
	}

	return checkStagedHolds(ctx, pool, staging)
}

// checkStagedHolds checks each change hold of a staged backup with the rules of
// a stored hold. It returns backup.ErrCorrupt for a damaged one, so a restore
// never brings in a hold that no person can release.
//
// Defense in depth: each read of the holds checks a row again and refuses the
// write. This check stays so that a bad row fails the restore and does not wait
// for a write.
func checkStagedHolds(ctx context.Context, pool pgQuerier, staging string) error {
	query := "SELECT " + strings.Join(changeHoldColumns(), ", ") + " FROM " + stagingTable(staging, changeHoldTable)

	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged change holds: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			h             changehold.Hold
			namespaceID   string
			tool          string
			started       int64
			stored        bool
			refused       bool
			accepted      string
			opened, ended pgtype.Int8
		)

		scanErr := rows.Scan(&h.UnitID, &h.Cause, &h.Job, &h.Phase, &namespaceID, &tool, &h.Operation, &h.Token,
			&started, &opened, &h.OpenCode, &ended, &h.EndKind, &h.EndedBy, &h.EndReason, &stored, &refused,
			&h.BaseStateVersionID, &accepted)
		if scanErr != nil {
			return fmt.Errorf("read staged change holds: %w", backup.ErrExportRead)
		}

		h.StartedAt, h.OpenedAt, h.EndedAt = time.UnixMilli(started).UTC(), holdTime(opened), holdTime(ended)

		if !changehold.ValidAcceptedOutcome(accepted) || (accepted != "" && h.OpenedAt.IsZero()) {
			return fmt.Errorf("%w: invalid accepted outcome of a change hold", backup.ErrCorrupt)
		}

		if holdErr := h.Validate(); holdErr != nil {
			return fmt.Errorf("%w: a change hold: %w", backup.ErrCorrupt, holdErr)
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged change holds: %w", backup.ErrExportRead)
	}

	return nil
}

// mergeChangeHolds merges the change holds of the installation, in the schema
// previous, into the restored schema live, in tx. The row of the installation
// wins: a hold that a person released does not come back, and a hold from after
// the backup stays. A row that only the backup has stays too. Then each hold that
// did not end opens, because no job of either side runs after a restore. It
// returns the IDs of the restored units with an open hold, at most
// backup.MaxHeldUnits and one more.
func mergeChangeHolds(ctx context.Context, tx pgx.Tx, open auditlock.Open, live, previous string) ([]string, error) {
	now, err := storeNow(ctx, db.New(tx))
	if err != nil {
		return nil, err
	}

	restored, old := pgIdent(live), pgIdent(previous)

	merge := "INSERT INTO " + restored + ".change_holds (unit_id, cause, job_id, phase, namespace_id, tool, operation_id, claim_token, " +
		"started_at_ms, opened_at_ms, open_code, ended_at_ms, end_kind, ended_by, end_reason, state_stored, state_refused, base_state_version_id, accepted_outcome) " +
		"SELECT h.unit_id, h.cause, h.job_id, h.phase, " +
		"COALESCE((SELECT n.id FROM " + restored + ".workspaces AS w JOIN " + restored + ".namespaces AS n ON n.name = w.namespace WHERE w.id = h.unit_id), " +
		"(SELECT n.id FROM " + restored + ".stacks AS s JOIN " + restored + ".namespaces AS n ON n.name = s.namespace WHERE s.id = h.unit_id), h.namespace_id), " +
		"h.tool, h.operation_id, h.claim_token, h.started_at_ms, h.opened_at_ms, h.open_code, " +
		"h.ended_at_ms, h.end_kind, h.ended_by, h.end_reason, h.state_stored, h.state_refused, h.base_state_version_id, h.accepted_outcome " +
		"FROM " + old + ".change_holds AS h WHERE true " +
		"ON CONFLICT (unit_id, cause, job_id, phase) DO UPDATE SET " +
		"namespace_id = excluded.namespace_id, tool = excluded.tool, operation_id = excluded.operation_id, claim_token = excluded.claim_token, " +
		"started_at_ms = excluded.started_at_ms, opened_at_ms = excluded.opened_at_ms, open_code = excluded.open_code, ended_at_ms = excluded.ended_at_ms, " +
		"end_kind = excluded.end_kind, ended_by = excluded.ended_by, end_reason = excluded.end_reason, " +
		"state_stored = excluded.state_stored, state_refused = excluded.state_refused, " +
		"base_state_version_id = excluded.base_state_version_id, accepted_outcome = excluded.accepted_outcome"

	openAll := "UPDATE " + restored + ".change_holds SET opened_at_ms = $1, open_code = $2 " +
		"WHERE ended_at_ms IS NULL AND opened_at_ms IS NULL"

	list := "SELECT DISTINCT h.unit_id FROM " + restored + ".change_holds AS h WHERE h.ended_at_ms IS NULL " +
		"AND (EXISTS (SELECT 1 FROM " + restored + ".workspaces AS w WHERE w.id = h.unit_id) " +
		"OR EXISTS (SELECT 1 FROM " + restored + ".stacks AS s WHERE s.id = h.unit_id)) " +
		"ORDER BY h.unit_id LIMIT $1"

	if _, err = statementOf(merge).exec(ctx, tx); err != nil {
		return nil, fmt.Errorf("merge change holds: %w", err)
	}

	swap := restoreJobTx{
		q:       open.Queries(),
		tx:      tx,
		locked:  auditlock.Tx{},
		open:    open,
		attempt: nil,
		starts:  nil,
		logger:  nil,
	}
	if err = swap.openOwnedHolds(ctx, now, live, previous); err != nil {
		return nil, fmt.Errorf("open owned change holds: %w", err)
	}

	// A missing unit or changed owner still needs the fence. No namespace
	// may receive a job ID on the strength of a rewritten owner alone.
	if _, err = statementOf(openAll).exec(ctx, tx, now, string(changehold.OpenRestored)); err != nil {
		return nil, fmt.Errorf("open the restored change holds: %w", err)
	}

	rows, err := statementOf(list).query(ctx, tx, backup.MaxHeldUnits+1)
	if err != nil {
		return nil, fmt.Errorf("list the held units: %w", err)
	}

	units, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the held units: %w", err)
	}

	return units, nil
}
