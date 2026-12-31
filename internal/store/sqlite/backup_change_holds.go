package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/backup"
)

// Column names that the change holds share with other tables.
const (
	backupColCause     = "cause"
	backupColPhase     = "phase"
	backupColEndReason = "end_reason"
)

// changeHoldTable is the name of the table of the change holds.
const changeHoldTable = "change_holds"

// changeHoldColumns returns the columns of the change holds for a backup and for
// the merge of a restore.
func changeHoldColumns() []string {
	return []string{
		backupColUnitID,
		backupColCause,
		backupColJobID,
		backupColPhase,
		backupColNamespaceID,
		backupColTool,
		backupColOperationID,
		backupColClaimToken,
		backupColStartedAtMs,
		"opened_at_ms",
		"open_code",
		backupColEndedAtMs,
		"end_kind",
		"ended_by",
		backupColEndReason,
		"state_stored",
		"state_refused",
		"base_state_version_id",
		"accepted_outcome",
	}
}

// checkStagedJobsAndHolds checks the job rows of a staged backup, then its change
// holds.
func checkStagedJobsAndHolds(ctx context.Context, conn *sql.DB) error {
	if err := checkStagedJobs(ctx, conn); err != nil {
		return err
	}

	return checkStagedHolds(ctx, conn)
}

// checkStagedHolds checks each change hold of a staged backup with the rules of
// a stored hold. It returns backup.ErrCorrupt for a damaged one, so a restore
// never brings in a hold that no person can release.
//
// Defense in depth: each read of the holds checks a row again and refuses the
// write. This check stays so that a bad row fails the restore and does not wait
// for a write.
func checkStagedHolds(ctx context.Context, conn *sql.DB) error {
	query := "SELECT " + strings.Join(changeHoldColumns(), ", ") + " FROM " + changeHoldTable

	rows, err := statementOf(query).query(ctx, conn)
	if err != nil {
		return fmt.Errorf("read staged change holds: %w", backup.ErrExportRead)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	for rows.Next() {
		var (
			h             changehold.Hold
			namespaceID   string
			tool          string
			started       int64
			stored        bool
			refused       bool
			accepted      string
			opened, ended sql.NullInt64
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

// mergeChangeHolds merges the change holds of the installation, attached as live,
// into the staged file, in tx. The row of the installation wins: a hold that a
// person released does not come back, and a hold from after the backup stays. A
// row that only the backup has stays too. Then each hold that did not end opens,
// because no job of either side runs after a restore. It returns the IDs of the
// restored units with an open hold, at most backup.MaxHeldUnits and one more.
func mergeChangeHolds(ctx context.Context, tx *sql.Tx) ([]string, error) {
	now, err := storeNow(ctx, db.New(tx))
	if err != nil {
		return nil, err
	}

	const merge = "INSERT INTO main.change_holds (unit_id, cause, job_id, phase, namespace_id, tool, operation_id, claim_token, " +
		"started_at_ms, opened_at_ms, open_code, ended_at_ms, end_kind, ended_by, end_reason, state_stored, state_refused, base_state_version_id, accepted_outcome) " +
		"SELECT h.unit_id, h.cause, h.job_id, h.phase, " +
		"COALESCE((SELECT n.id FROM main.workspaces AS w JOIN main.namespaces AS n ON n.name = w.namespace WHERE w.id = h.unit_id), " +
		"(SELECT n.id FROM main.stacks AS s JOIN main.namespaces AS n ON n.name = s.namespace WHERE s.id = h.unit_id), h.namespace_id), " +
		"h.tool, h.operation_id, h.claim_token, h.started_at_ms, h.opened_at_ms, h.open_code, " +
		"h.ended_at_ms, h.end_kind, h.ended_by, h.end_reason, h.state_stored, h.state_refused, h.base_state_version_id, h.accepted_outcome " +
		"FROM live.change_holds AS h WHERE true " +
		"ON CONFLICT (unit_id, cause, job_id, phase) DO UPDATE SET " +
		"namespace_id = excluded.namespace_id, tool = excluded.tool, operation_id = excluded.operation_id, claim_token = excluded.claim_token, " +
		"started_at_ms = excluded.started_at_ms, opened_at_ms = excluded.opened_at_ms, open_code = excluded.open_code, ended_at_ms = excluded.ended_at_ms, " +
		"end_kind = excluded.end_kind, ended_by = excluded.ended_by, end_reason = excluded.end_reason, " +
		"state_stored = excluded.state_stored, state_refused = excluded.state_refused, " +
		"base_state_version_id = excluded.base_state_version_id, accepted_outcome = excluded.accepted_outcome"

	const openAll = "UPDATE main.change_holds SET opened_at_ms = ?, open_code = ? " +
		"WHERE ended_at_ms IS NULL AND opened_at_ms IS NULL"

	const list = "SELECT DISTINCT h.unit_id FROM main.change_holds AS h WHERE h.ended_at_ms IS NULL " +
		"AND (EXISTS (SELECT 1 FROM main.workspaces AS w WHERE w.id = h.unit_id) " +
		"OR EXISTS (SELECT 1 FROM main.stacks AS s WHERE s.id = h.unit_id)) " +
		"ORDER BY h.unit_id LIMIT ?"

	if _, err = statementOf(merge).exec(ctx, tx); err != nil {
		return nil, fmt.Errorf("merge change holds: %w", err)
	}

	if err = openOwnedHolds(ctx, tx, now); err != nil {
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

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	var units []string

	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			return nil, fmt.Errorf("list the held units: %w", scanErr)
		}

		units = append(units, id)
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("list the held units: %w", rowsErr)
	}

	return units, nil
}
