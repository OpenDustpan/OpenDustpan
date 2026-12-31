package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/pkg/backup"
)

// pgCopyItemKeyTables holds the COPY columns of the item key table, in the
// order of backup.Tables.
func pgCopyItemKeyTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "item_keys",
			columns: []string{
				"id", pgColNamespaceID, pgColScopeID, pgColKind, pgColItem, pgColWrapperID, pgColCreatedAtMs,
				"shredded_at_ms", "blob_version", "blob_size", "blob_md5", "blob_attempt",
			},
			orderBy: []string{"id"},
		},
	}
}

// checkStagedOwnedRows checks the rows of a staged backup that belong to a
// namespace and carry a rule of their own: the saved views and the item keys.
func checkStagedOwnedRows(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagedSavedViews(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedItemKeys(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedFileSets(ctx, pool, staging); err != nil {
		return err
	}

	return checkStagedJobArtifacts(ctx, pool, staging)
}

// maxStagingIdent is the longest identifier that PostgreSQL keeps in full.
const maxStagingIdent = 63

// checkStagingIdent checks the name of the staging schema before a query
// names it. The name must be 1 to 63 characters of a-z, 0-9 and "_", and must
// not start with a digit. It returns backup.ErrCorrupt for any other name.
//
// Defense in depth: the server makes the staging name from random bytes, and
// pgIdent quotes it. This check stays so that a new caller cannot put a name
// from outside the process into the SQL text.
func checkStagingIdent(staging string) error {
	if staging == "" || len(staging) > maxStagingIdent || (staging[0] >= '0' && staging[0] <= '9') {
		return fmt.Errorf("staging schema name is not valid: %w", backup.ErrCorrupt)
	}

	for i := range len(staging) {
		c := staging[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return fmt.Errorf("staging schema name is not valid: %w", backup.ErrCorrupt)
		}
	}

	return nil
}

// checkStagedItemKeys checks each item key row of a staged backup with the
// rules of a new record. A row that fails makes the backup corrupt, so a
// restore never brings in a record that the server would not have stored. It
// returns backup.ErrCorrupt.
//
// Defense in depth: the store checks a row again when it reads it. This check
// stays so that a bad row fails the restore and does not wait for a reader.
func checkStagedItemKeys(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagingIdent(staging); err != nil {
		return err
	}

	query := "SELECT k.id, n.name, k.scope_id, k.kind, k.item, k.wrapper_id, k.created_at_ms, k.shredded_at_ms, k.blob_version, k.blob_size, k.blob_md5, k.blob_attempt FROM " +
		stagingTable(
			staging,
			"item_keys",
		) + " AS k LEFT JOIN " + stagingTable(
		staging,
		"namespaces",
	) +
		" AS n ON n.id = k.namespace_id"

	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged item keys: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			row       codec.ItemKeyRow
			namespace *string
		)

		scanErr := rows.Scan(&row.ID, &namespace, &row.ScopeID, &row.Kind, &row.Item, &row.WrapperID,
			&row.CreatedAtMs, &row.ShreddedAtMs, &row.BlobVersion, &row.BlobSize, &row.BlobMd5, &row.BlobAttempt)
		if scanErr != nil {
			return fmt.Errorf("read staged item keys: %w", backup.ErrExportRead)
		}

		// A record of a namespace that the backup does not hold is corrupt. The
		// LEFT JOIN keeps such a row in the result, and the NULL name fails it.
		if namespace == nil {
			return fmt.Errorf("staged item key %q has no namespace: %w", row.ID, backup.ErrCorrupt)
		}

		row.Namespace = *namespace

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
func checkStagedJobArtifacts(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagingIdent(staging); err != nil {
		return err
	}

	if err := checkStagedLogNamespaces(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedLogChunks(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedJobNamespaces(ctx, pool, staging); err != nil {
		return err
	}

	if err := checkStagedLogExpiries(ctx, pool, staging); err != nil {
		return err
	}

	return checkStagedPlans(ctx, pool, staging)
}

// checkStagedPlans checks that each plan of a staged backup names a namespace that the
// backup holds, and that its body is the plan of its row. It returns backup.ErrCorrupt.
func checkStagedPlans(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagingIdent(staging); err != nil {
		return err
	}

	query := "SELECT p.id, n.id, p.body, p.expires_at_ms FROM " + stagingTable(
		staging,
		"job_plans",
	) + " AS p LEFT JOIN " +
		stagingTable(
			staging,
			"namespaces",
		) + " AS n ON n.id = p.namespace_id"

	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged plans: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			id, body  string
			ns        *string
			expiresMs int64
		)

		if scanErr := rows.Scan(&id, &ns, &body, &expiresMs); scanErr != nil {
			return fmt.Errorf("read staged plans: %w", backup.ErrExportRead)
		}

		if ns == nil {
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
func checkStagedJobNamespaces(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagingIdent(staging); err != nil {
		return err
	}

	for _, table := range []string{jobLogsTable, "job_plans"} {
		var (
			strays int64
			first  string
		)

		query := "SELECT COUNT(*), COALESCE(MIN(t.id), '') FROM " + stagingTable(
			staging,
			table,
		) + " AS t LEFT JOIN " + stagingTable(
			staging,
			"jobs",
		) +
			" AS j ON j.id = t.job_id WHERE j.id IS NULL OR j.namespace_id <> t.namespace_id"
		if err := statementOf(query).queryRow(ctx, pool).Scan(&strays, &first); err != nil {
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
func checkStagedLogExpiries(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagingIdent(staging); err != nil {
		return err
	}

	var unnamed int64

	// The walk below starts after the empty ID, so it would not see these rows. The store
	// never writes one.
	err := statementOf(
		"SELECT COUNT(*) FROM "+stagingTable(staging, jobLogsTable)+" WHERE job_id = ''",
	).queryRow(ctx, pool).
		Scan(&unnamed)
	if err != nil {
		return fmt.Errorf("read staged log versions: %w", backup.ErrExportRead)
	}

	if unnamed > 0 {
		return fmt.Errorf("staged job_logs has %d rows with no job ID: %w", unnamed, backup.ErrCorrupt)
	}

	next := statementOf(
		"SELECT COALESCE(MIN(job_id), '') FROM " + stagingTable(staging, jobLogsTable) + " WHERE job_id > $1",
	)

	for jobID := ""; ; {
		if err = next.queryRow(ctx, pool, jobID).Scan(&jobID); err != nil {
			return fmt.Errorf("read staged log versions: %w", backup.ErrExportRead)
		}

		if jobID == "" {
			return nil
		}

		if jobErr := checkStagedLogsOfJob(ctx, pool, staging, jobID); jobErr != nil {
			return jobErr
		}
	}
}

// checkStagedLogsOfJob does the check of checkStagedLogExpiries for the job jobID.
//
// Defense in depth: checkStagedJobNamespaces refuses a log version with no job too. The
// refusal here stays so that this check never skips a row.
func checkStagedLogsOfJob(ctx context.Context, pool pgQuerier, staging, jobID string) error {
	if err := checkStagingIdent(staging); err != nil {
		return err
	}

	var namespaceID, body string

	err := statementOf(
		"SELECT namespace_id, body FROM "+stagingTable(staging, "jobs")+" WHERE id = $1",
	).queryRow(ctx, pool, jobID).
		Scan(&namespaceID, &body)
	if errors.Is(err, pgx.ErrNoRows) {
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
		"SELECT id, expires_at_ms FROM "+stagingTable(staging, jobLogsTable)+" WHERE job_id = $1 AND namespace_id = $2",
	).query(ctx, pool, jobID, namespaceID)
	if err != nil {
		return fmt.Errorf("read staged log versions: %w", backup.ErrExportRead)
	}

	defer rows.Close()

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
func checkStagedLogChunks(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagingIdent(staging); err != nil {
		return err
	}

	query := "SELECT c.log_id, c.seq, c.sha256, c.size, l.id, l.job_id, c.blob_key, c.confirmed = 1 FROM " + stagingTable(
		staging,
		"job_log_chunks",
	) +
		" AS c LEFT JOIN " + stagingTable(
		staging,
		jobLogsTable,
	) +
		" AS l ON l.id = c.log_id AND l.namespace_id = c.namespace_id"

	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged log chunks: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			logID, sha, blobKey string
			seq, size           int64
			log, jobID          *string
			confirmed           bool
		)

		if scanErr := rows.Scan(&logID, &seq, &sha, &size, &log, &jobID, &blobKey, &confirmed); scanErr != nil {
			return fmt.Errorf("read staged log chunks: %w", backup.ErrExportRead)
		}

		if log == nil || jobID == nil {
			return fmt.Errorf("staged chunk %d of log %q has no log version: %w", seq, logID, backup.ErrCorrupt)
		}

		check := jobstore.ChunkRowCheck{
			Job: *jobID, Log: logID, Seq: seq, Size: size, SHA256: sha, Confirmed: confirmed, BlobKey: blobKey,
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

// checkStagedLogNamespaces refuses a staged log version or log chunk row of a
// namespace that the backup does not hold. It returns backup.ErrCorrupt.
func checkStagedLogNamespaces(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagingIdent(staging); err != nil {
		return err
	}

	for _, table := range []string{jobLogsTable, "job_log_chunks"} {
		var orphans int64

		query := "SELECT COUNT(*) FROM " + stagingTable(staging, table) + " AS t LEFT JOIN " +
			stagingTable(staging, "namespaces") + " AS n ON n.id = t.namespace_id WHERE n.id IS NULL"
		if err := statementOf(query).queryRow(ctx, pool).Scan(&orphans); err != nil {
			return fmt.Errorf("read staged %s: %w", table, backup.ErrExportRead)
		}

		if orphans > 0 {
			return fmt.Errorf("staged %s has %d rows with no namespace: %w", table, orphans, backup.ErrCorrupt)
		}
	}

	return nil
}
