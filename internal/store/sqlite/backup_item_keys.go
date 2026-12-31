package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/backup"
)

// sqliteItemKeyBackupTables holds the backup columns of the item key table,
// in the order of backup.Tables.
func sqliteItemKeyBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: "item_keys",
			columns: []string{
				"id", backupColNamespaceID, backupColScopeID, backupColKind, "item", backupColWrapperID,
				backupColCreatedAtMs, "shredded_at_ms", "blob_version", "blob_size", "blob_md5", "blob_attempt",
			},
		},
	}
}

// checkStagedOwnedRows checks the rows of a staged backup that belong to a
// namespace and carry a rule of their own: the saved views, the item keys and
// the removal alert markers.
func checkStagedOwnedRows(ctx context.Context, conn *sql.DB, restoreAt time.Time) error {
	if err := checkStagedSavedViews(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedItemKeys(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedRemovalAlerts(ctx, conn, restoreAt); err != nil {
		return err
	}

	if err := checkStagedFileSets(ctx, conn); err != nil {
		return err
	}

	return checkStagedJobArtifacts(ctx, conn)
}

// checkStagedItemKeys checks each item key row of a staged backup with the
// rules of a new record. A row that fails makes the backup corrupt, so a
// restore never brings in a record that the server would not have stored. It
// returns backup.ErrCorrupt.
//
// Defense in depth: the store checks a row again when it reads it. This check
// stays so that a bad row fails the restore and does not wait for a reader.
func checkStagedItemKeys(ctx context.Context, conn *sql.DB) error {
	const query = `SELECT k.id, n.name, k.scope_id, k.kind, k.item, k.wrapper_id, k.created_at_ms, k.shredded_at_ms,
	k.blob_version, k.blob_size, k.blob_md5, k.blob_attempt
FROM item_keys AS k LEFT JOIN namespaces AS n ON n.id = k.namespace_id`

	rows, err := statementOf(query).query(ctx, conn)
	if err != nil {
		return fmt.Errorf("read staged item keys: %w", backup.ErrExportRead)
	}

	defer func() {
		_ = rows.Close() //nolint:errcheck // Read-only check handle.
	}()

	for rows.Next() {
		var (
			row       codec.ItemKeyRow
			namespace sql.NullString
		)

		scanErr := rows.Scan(&row.ID, &namespace, &row.ScopeID, &row.Kind, &row.Item, &row.WrapperID,
			&row.CreatedAtMs, &row.ShreddedAtMs, &row.BlobVersion, &row.BlobSize, &row.BlobMd5, &row.BlobAttempt)
		if scanErr != nil {
			return fmt.Errorf("read staged item keys: %w", backup.ErrExportRead)
		}

		// A record of a namespace that the backup does not hold is corrupt. The
		// LEFT JOIN keeps such a row in the result, and the NULL name fails it.
		if !namespace.Valid {
			return fmt.Errorf("staged item key %q has no namespace: %w", row.ID, backup.ErrCorrupt)
		}

		row.Namespace = namespace.String

		if _, keyErr := codec.FromItemKeyRow(row); keyErr != nil {
			return fmt.Errorf("staged item key %q is not valid: %w: %w", row.ID, keyErr, backup.ErrCorrupt)
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged item keys: %w", backup.ErrExportRead)
	}

	return nil
}

// jobLogsTable is the table of the log versions of jobs.
const jobLogsTable = "job_logs"

// checkStagedJobArtifacts checks the rows of plans, log versions and log chunks
// of a staged backup: each row names a namespace that the backup holds, each
// chunk row belongs to a log version of its namespace and has the rules of a
// reserve, and each plan body is the plan of its row. A row that fails makes the backup
// corrupt. It returns backup.ErrCorrupt.
//
// Defense in depth: the store checks a plan again when it reads it. This check
// stays so that a bad row fails the restore and does not wait for a reader.
func checkStagedJobArtifacts(ctx context.Context, conn *sql.DB) error {
	for _, table := range []string{jobLogsTable, "job_log_chunks"} {
		var orphans int64

		query := "SELECT COUNT(*) FROM " + table + " AS t LEFT JOIN namespaces AS n ON n.id = t.namespace_id " +
			"WHERE n.id IS NULL"
		if err := statementOf(query).queryRow(ctx, conn).Scan(&orphans); err != nil {
			return fmt.Errorf("read staged %s: %w", table, backup.ErrExportRead)
		}

		if orphans > 0 {
			return fmt.Errorf("staged %s has %d rows with no namespace: %w", table, orphans, backup.ErrCorrupt)
		}
	}

	if err := checkStagedLogChunks(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedJobNamespaces(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedLogExpiries(ctx, conn); err != nil {
		return err
	}

	return checkStagedPlans(ctx, conn)
}

// checkStagedPlans checks each plan row of a staged backup. It returns backup.ErrCorrupt.
func checkStagedPlans(ctx context.Context, conn *sql.DB) error {
	rows, err := statementOf(`SELECT p.id, n.id, p.body, p.expires_at_ms FROM job_plans AS p
LEFT JOIN namespaces AS n ON n.id = p.namespace_id`).query(ctx, conn)
	if err != nil {
		return fmt.Errorf("read staged plans: %w", backup.ErrExportRead)
	}

	defer func() {
		_ = rows.Close() //nolint:errcheck // Read-only check handle.
	}()

	for rows.Next() {
		var (
			id, body  string
			ns        sql.NullString
			expiresMs int64
		)

		if scanErr := rows.Scan(&id, &ns, &body, &expiresMs); scanErr != nil {
			return fmt.Errorf("read staged plans: %w", backup.ErrExportRead)
		}

		if !ns.Valid {
			return fmt.Errorf("staged plan %q has no namespace: %w", id, backup.ErrCorrupt)
		}

		if bodyErr := jobstore.CheckPlanRow(id, body, expiresMs); bodyErr != nil {
			return fmt.Errorf("staged plan %q is not valid: %w: %w", id, bodyErr, backup.ErrCorrupt)
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged plans: %w", backup.ErrExportRead)
	}

	return nil
}

// checkStagedJobNamespaces checks that each plan and each log version of a staged backup,
// also of a job proxy, has its job in its own namespace. It returns backup.ErrCorrupt.
//
// No foreign key covers this. The server never deletes a job, and an export reads all
// tables in one snapshot, so a healthy backup holds no such row. The retention reads an
// item together with its job in one namespace, so it would keep such a row with no trace.
func checkStagedJobNamespaces(ctx context.Context, conn *sql.DB) error {
	for _, table := range []string{jobLogsTable, "job_plans"} {
		var (
			strays int64
			first  string
		)

		query := "SELECT COUNT(*), COALESCE(MIN(t.id), '') FROM " + table + " AS t LEFT JOIN jobs AS j ON j.id = t.job_id " +
			"WHERE j.id IS NULL OR j.namespace_id <> t.namespace_id"
		if err := statementOf(query).queryRow(ctx, conn).Scan(&strays, &first); err != nil {
			return fmt.Errorf("read staged %s: %w", table, backup.ErrExportRead)
		}

		if strays > 0 {
			return fmt.Errorf("staged %s has %d rows with no job in their namespace, the first is %q: %w",
				table, strays, first, backup.ErrCorrupt)
		}
	}

	return nil
}

// checkStagedLogExpiries checks that the row of each log version of a staged backup holds
// the end of the retention period that its job records. It returns backup.ErrCorrupt.
//
// Defense in depth: the sweep of the expired items reads the record of an item too, so a
// row with an end that is too early redacts nothing. This check stays because a row with
// no end or a late one would keep the content with no trace.
//
// It reads the body of each job one time and apart from the log rows. A join gives the
// body again for each log version, which exhausts the memory for a job with many of them.
func checkStagedLogExpiries(ctx context.Context, conn *sql.DB) error {
	var unnamed int64

	// The walk below starts after the empty ID, so it would not see these rows. The store
	// never writes one.
	err := statementOf("SELECT COUNT(*) FROM job_logs WHERE job_id = ''").queryRow(ctx, conn).Scan(&unnamed)
	if err != nil {
		return fmt.Errorf("read staged log versions: %w", backup.ErrExportRead)
	}

	if unnamed > 0 {
		return fmt.Errorf("staged job_logs has %d rows with no job ID: %w", unnamed, backup.ErrCorrupt)
	}

	next := statementOf("SELECT COALESCE(MIN(job_id), '') FROM job_logs WHERE job_id > ?")

	for jobID := ""; ; {
		if err = next.queryRow(ctx, conn, jobID).Scan(&jobID); err != nil {
			return fmt.Errorf("read staged log versions: %w", backup.ErrExportRead)
		}

		if jobID == "" {
			return nil
		}

		if jobErr := checkStagedLogsOfJob(ctx, conn, jobID); jobErr != nil {
			return jobErr
		}
	}
}

// checkStagedLogsOfJob does the check of checkStagedLogExpiries for the job jobID.
//
// Defense in depth: checkStagedJobNamespaces refuses a log version with no job too. The
// refusal here stays so that this check never skips a row.
func checkStagedLogsOfJob(ctx context.Context, conn *sql.DB, jobID string) error {
	var namespaceID, body string

	err := statementOf(
		"SELECT namespace_id, body FROM jobs WHERE id = ?",
	).queryRow(ctx, conn, jobID).
		Scan(&namespaceID, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("the job %q of a staged log version is missing: %w", jobID, backup.ErrCorrupt)
	}

	if err != nil {
		return fmt.Errorf("read a staged job: %w", backup.ErrExportRead)
	}

	logs, err := jobstore.ParseLogExpiries(body)
	if err != nil {
		return fmt.Errorf("staged job %q is not valid: %w: %w", jobID, err, backup.ErrCorrupt)
	}

	rows, err := statementOf(
		"SELECT id, expires_at_ms FROM job_logs WHERE job_id = ? AND namespace_id = ?",
	).query(ctx, conn, jobID, namespaceID)
	if err != nil {
		return fmt.Errorf("read staged log versions: %w", backup.ErrExportRead)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	for rows.Next() {
		var (
			id        string
			expiresMs int64
		)

		if scanErr := rows.Scan(&id, &expiresMs); scanErr != nil {
			return fmt.Errorf("read staged log versions: %w", backup.ErrExportRead)
		}

		if rowErr := logs.CheckRow(id, expiresMs); rowErr != nil {
			return fmt.Errorf("staged log version %q is not valid: %w: %w", id, rowErr, backup.ErrCorrupt)
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged log versions: %w", backup.ErrExportRead)
	}

	return nil
}

// checkStagedLogChunks checks each log chunk row of a staged backup: the row
// names a log version of the same namespace, and its number, size and hash
// have the rules of a reserve. It returns backup.ErrCorrupt.
//
// Defense in depth: a reader checks the hash of a log again. This check stays
// so that a bad row fails the restore and does not wait for a reader.
func checkStagedLogChunks(ctx context.Context, conn *sql.DB) error {
	rows, err := statementOf(
		`SELECT c.log_id, c.seq, c.sha256, c.size, l.id, l.job_id, c.blob_key, c.confirmed = 1 FROM job_log_chunks AS c
LEFT JOIN job_logs AS l ON l.id = c.log_id AND l.namespace_id = c.namespace_id`,
	).query(ctx, conn)
	if err != nil {
		return fmt.Errorf("read staged log chunks: %w", backup.ErrExportRead)
	}

	defer func() {
		_ = rows.Close() //nolint:errcheck // Read-only check handle.
	}()

	for rows.Next() {
		var (
			logID, sha, blobKey string
			seq, size           int64
			log, jobID          sql.NullString
			confirmed           bool
		)

		if scanErr := rows.Scan(&logID, &seq, &sha, &size, &log, &jobID, &blobKey, &confirmed); scanErr != nil {
			return fmt.Errorf("read staged log chunks: %w", backup.ErrExportRead)
		}

		if !log.Valid || !jobID.Valid {
			return fmt.Errorf("staged chunk %d of log %q has no log version: %w", seq, logID, backup.ErrCorrupt)
		}

		check := jobstore.ChunkRowCheck{
			Job: jobID.String, Log: logID, Seq: seq, Size: size, SHA256: sha, Confirmed: confirmed, BlobKey: blobKey,
		}

		if chunkErr := jobstore.CheckChunkRow(&check); chunkErr != nil {
			return fmt.Errorf("staged chunk %d of log %q is not valid: %w: %w", seq, logID, chunkErr, backup.ErrCorrupt)
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged log chunks: %w", backup.ErrExportRead)
	}

	return nil
}
