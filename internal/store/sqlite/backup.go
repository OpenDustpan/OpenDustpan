package sqlite

import (
	"context"
	"crypto/md5" //nolint:gosec // Size only: state versions carry an MD5 by protocol, not for security.
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/store/blobrefs"
	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/workspace"
)

var (
	_ backup.Registry  = (*Store)(nil)
	_ backup.Inspector = (*Store)(nil)
	_ backup.KeyPeeker = (*Store)(nil)
)

// CreateBackup implements backup.Registry: it stores r as a running backup.
// The row carries no fence: it describes the installation, not one namespace.
func (s *Store) CreateBackup(ctx context.Context, r backup.Record) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row := codec.ToBackupRow(r)

	n, err := s.queries.CreateBackup(ctx, db.CreateBackupParams{
		ID:          row.ID,
		State:       row.State,
		StartedAtMs: row.StartedAtMs,
		EndedAtMs:   optionalMillis(r.EndedAt),
		Target:      row.Target,
		Error:       row.Error,
	})
	if err != nil {
		return fmt.Errorf("insert backup: %w", err)
	}

	if n == 0 {
		return s.createBackupConflict(ctx, r.ID)
	}

	return nil
}

// GetBackup implements backup.Registry.
func (s *Store) GetBackup(ctx context.Context, id backup.ID) (backup.Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.fetchBackup(ctx, id)
}

// fetchBackup reads one backup row. The caller holds the store lock.
func (s *Store) fetchBackup(ctx context.Context, id backup.ID) (backup.Record, error) {
	row, err := s.queries.GetBackup(ctx, id.String())
	if errors.Is(err, sql.ErrNoRows) {
		return backup.Record{}, backup.ErrNotFound
	}

	if err != nil {
		return backup.Record{}, fmt.Errorf("select backup: %w", err)
	}

	return backupFromRow(row)
}

// GetBackupStatus implements backup.Registry: the backup row and the claim
// expiries of its operation, read in one statement.
func (s *Store) GetBackupStatus(ctx context.Context, id backup.ID) (backup.Record, durable.ExpiryCounts, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetBackupStatus(ctx, db.GetBackupStatusParams{
		Prefix: backup.OperationKeyPrefix,
		Kind:   string(backup.OperationKind),
		ID:     id.String(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return backup.Record{}, durable.ExpiryCounts{}, backup.ErrNotFound
	}
	if err != nil {
		return backup.Record{}, durable.ExpiryCounts{}, fmt.Errorf("select backup status: %w", err)
	}
	record, err := backupFromRow(row.Backup)
	if err != nil {
		return backup.Record{}, durable.ExpiryCounts{}, err
	}
	return record, durable.ExpiryCounts{
		Expiries: int(row.ExpiryCount), Living: int(row.LivingExpiryCount),
	}, nil
}

// ListBackups implements backup.Registry: every backup row, newest first.
func (s *Store) ListBackups(ctx context.Context) ([]backup.Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := s.queries.ListBackups(ctx)
	if err != nil {
		return nil, fmt.Errorf("select backups: %w", err)
	}

	out := make([]backup.Record, 0, len(rows))

	for _, row := range rows {
		r, err := backupFromRow(row)
		if err != nil {
			return nil, err
		}

		out = append(out, r)
	}

	return out, nil
}

// StartBackup implements backup.Registry: it stores r as a running backup and
// starts the operation start in one transaction. It reports ErrAlreadyExists
// when the ID is taken, and ErrAlreadyRunning when the unique index on
// running backups refuses the row. A failed start changes nothing.
func (s *Store) StartBackup(ctx context.Context, r backup.Record, start durable.StartRequest) error {
	if err := checkBackupStart(r, start); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inMinimumTx(ctx, func(q *db.Queries) error {
		_, err := startBackupTx(ctx, q, r, start)

		return err
	})
}

// StartBackupClaimed implements backup.Registry: it starts backup r as
// StartBackup does, and claims the new operation for claim in the same
// transaction. It returns the claimed operation.
func (s *Store) StartBackupClaimed(
	ctx context.Context, r backup.Record, start durable.StartRequest, claim durable.StartClaim,
) (durable.Operation, error) {
	if err := claim.Validate(); err != nil {
		return durable.Operation{}, err
	}

	if err := checkBackupStart(r, start); err != nil {
		return durable.Operation{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var op durable.Operation

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
		started, err := startBackupTx(ctx, q, r, start)
		if err != nil {
			return err
		}

		op, err = claimStarted(ctx, q, started.ID, claim)

		return err
	})
	if err != nil {
		return durable.Operation{}, err
	}

	return op, nil
}

// checkBackupStart checks the operation start of backup r before a start.
func checkBackupStart(r backup.Record, start durable.StartRequest) error {
	if err := start.Validate(); err != nil {
		return err
	}

	// Defense in depth: the service builds the request from the backup ID.
	// This check stays so that no caller can start the row of one backup
	// with the operation of another kind or key.
	if start.Key != backup.OperationKey(r.ID) || start.Kind != backup.OperationKind {
		return fmt.Errorf("start backup %s: operation %q of kind %q: %w",
			r.ID, start.Key, start.Kind, durable.ErrKeyConflict)
	}

	return nil
}

// startBackupTx stores r as a running backup and starts the operation start,
// in the transaction of q, and returns the new operation.
func startBackupTx(
	ctx context.Context, q *db.Queries, r backup.Record, start durable.StartRequest,
) (durable.Operation, error) {
	row := codec.ToBackupRow(r)

	n, err := q.CreateBackup(ctx, db.CreateBackupParams{
		ID:          row.ID,
		State:       string(backup.StateRunning),
		StartedAtMs: row.StartedAtMs,
		EndedAtMs:   optionalMillis(r.EndedAt),
		Target:      row.Target,
		Error:       "",
	})
	if err != nil {
		return durable.Operation{}, fmt.Errorf("insert backup: %w", err)
	}

	if n == 0 {
		return durable.Operation{}, backupConflict(ctx, q, r.ID)
	}

	op, created, err := startDurable(ctx, q, start)
	if err != nil {
		return durable.Operation{}, err
	}

	if !created {
		// A new row needs a new operation: a taken key is a start of
		// another backup.
		return durable.Operation{}, fmt.Errorf("start backup operation %q: %w", start.Key, durable.ErrKeyConflict)
	}

	return op, nil
}

// FinishBackup checks the live fence f and records the step and end of
// the running backup id in one transaction. A failed end also writes its
// audit entry. A successful end must name the attempt recorded on the row.
// A missing row returns ErrNotFound, a finished row ErrNotRunning, and
// a stale fence the durable sentinel. A refusal changes nothing.
func (s *Store) FinishBackup(
	ctx context.Context,
	f durable.StepFence,
	id backup.ID,
	end backup.End,
) (backup.Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var out backup.Record

	err := s.inStepTx(ctx, func(ctx context.Context, _ *sql.Tx, q *db.Queries) error {
		// The fence comes first: a stale claim changes nothing and learns
		// nothing about the row.
		if err := recordStep(ctx, q, f, nil); err != nil {
			return err
		}

		// Defense in depth: the fence checked above is live, but it must
		// belong to the operation of this backup. The service passes the
		// right fence; this check stays so that no caller can finish a row
		// under the claim of another operation.
		if err := ownsBackup(ctx, q, f, id); err != nil {
			return err
		}

		rec, err := finishRow(ctx, q, id, end)
		if err != nil {
			return err
		}

		out = rec

		if end.State() != backup.StateFailed {
			return nil
		}

		_, err = appendAuditEntry(ctx, q, backup.FailedEntry(id, end.EndedAt, end.Failure))

		return err
	})
	if err != nil {
		return backup.Record{}, err
	}

	return out, nil
}

// RecordBackupAttempt implements backup.Registry: it checks the fence f,
// records its step, stores attempt on the running backup id and appends
// entries, in one transaction. A fence that is not the live claim records nothing.
func (s *Store) RecordBackupAttempt(
	ctx context.Context, f durable.StepFence, id backup.ID, attempt string, entries []audit.Entry,
) error {
	// Defense in depth: the service passes valid entries; this check stays so
	// that no caller appends another entry with an attempt. It does not rely
	// on the service.
	if err := validServerEntries(entries); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inStepTx(ctx, func(ctx context.Context, _ *sql.Tx, q *db.Queries) error {
		if err := recordAttempt(ctx, q, f, id, attempt); err != nil {
			return err
		}

		for i := range entries {
			if _, err := appendAuditEntry(ctx, q, entries[i]); err != nil {
				return err
			}
		}

		return nil
	})
}

// validServerEntries returns the error of the first entry that is not a valid
// entry of the installation.
func validServerEntries(entries []audit.Entry) error {
	for i := range entries {
		if err := validServerEntry(entries[i]); err != nil {
			return err
		}
	}

	return nil
}

// recordAttempt checks the fence f, records its step and stores attempt on the
// running backup id, on the transaction of q.
func recordAttempt(ctx context.Context, q *db.Queries, f durable.StepFence, id backup.ID, attempt string) error {
	// The fence comes first: a stale claim changes nothing and learns
	// nothing about the row.
	if err := recordStep(ctx, q, f, nil); err != nil {
		return err
	}

	// Defense in depth: the fence checked above is live, but it must
	// belong to the operation of this backup. The service passes the
	// right fence; this check stays so that no caller records a step of
	// one backup under the claim of another operation.
	if err := ownsBackup(ctx, q, f, id); err != nil {
		return err
	}

	if err := backup.ValidAttempt(attempt); err != nil {
		return err
	}

	if err := checkRecordRow(ctx, q, id, attempt); err != nil {
		return err
	}

	n, err := q.RecordBackupAttempt(ctx, db.RecordBackupAttemptParams{Attempt: attempt, ID: id.String()})
	if err != nil {
		return fmt.Errorf("set the attempt of backup %s: %w", id, err)
	}

	if n == 0 {
		return backup.ErrNotRunning
	}

	return nil
}

// ownsBackup returns durable.ErrClaimLost unless the operation of f is the
// operation that runs backup id.
func ownsBackup(ctx context.Context, q *db.Queries, f durable.StepFence, id backup.ID) error {
	op, err := q.GetDurableOperation(ctx, string(f.Operation))
	if err != nil {
		return fmt.Errorf("select operation of the fence: %w", err)
	}

	if op.Kind != string(backup.OperationKind) || op.StartKey != backup.OperationKey(id) {
		return durable.ErrClaimLost
	}

	return nil
}

// checkRecordRow reads the backup row id for a record of the write-step
// attempt and compares attempt with the attempt that the row records. A
// missing row reports backup.ErrNotFound, a row that is not running reports
// backup.ErrNotRunning, and a row that names another attempt reports
// durable.ErrClaimLost and keeps its attempt.
func checkRecordRow(ctx context.Context, q *db.Queries, id backup.ID, attempt string) error {
	row, err := q.GetBackup(ctx, id.String())
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return backup.ErrNotFound
		}

		return fmt.Errorf("select backup: %w", err)
	}

	if row.State != string(backup.StateRunning) {
		return backup.ErrNotRunning
	}

	// Defense in depth: the fence check of the caller already refused a claim
	// that another holder took, and only the write step of the live claim
	// reaches this point. This check stays so that a second record of
	// another attempt never overwrites the attempt that the row names.
	if row.Attempt != "" && row.Attempt != attempt {
		return durable.ErrClaimLost
	}

	return nil
}

// finishRow applies end to the running row id in the transaction of q, and
// returns the finished row with the attempt that it already holds. It reports
// ErrNotFound for a missing row and ErrNotRunning for a row that is not
// running. For a successful end the row must record end.Attempt, the
// attempt of the manifest that the caller checked. A row that names another
// attempt stays running and reports durable.ErrClaimLost.
func finishRow(
	ctx context.Context,
	q *db.Queries,
	id backup.ID,
	end backup.End,
) (backup.Record, error) {
	// Defense in depth: the service checks the attempt of the manifest before
	// it calls the store, and the attempt compare below refuses an attempt that
	// the row does not record. This check stays so that a caller that skips the
	// service and a row with an unparsable attempt never reach a succeeded row.
	if end.State() == backup.StateSucceeded {
		if err := backup.ValidAttempt(end.Attempt); err != nil {
			return backup.Record{}, err
		}
	}

	row, err := q.GetBackup(ctx, id.String())
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return backup.Record{}, backup.ErrNotFound
		}

		return backup.Record{}, fmt.Errorf("select backup: %w", err)
	}

	// Defense in depth: the fence check of the caller already refused a claim
	// that another holder took over, and only a write step under a new live
	// claim can change the row attempt. This check stays so that the row can
	// never read succeeded on an attempt whose manifest the caller did not
	// check.
	if end.State() == backup.StateSucceeded && row.Attempt != end.Attempt {
		return backup.Record{}, durable.ErrClaimLost
	}

	n, err := q.FinishBackup(ctx, db.FinishBackupParams{
		State:     string(end.State()),
		Error:     end.Failure.Text(),
		EndedAtMs: optionalMillis(end.EndedAt),
		ID:        id.String(),
	})
	if err != nil {
		return backup.Record{}, fmt.Errorf("finish backup: %w", err)
	}

	if n == 0 {
		return backup.Record{}, backup.ErrNotRunning
	}

	row, err = q.GetBackup(ctx, id.String())
	if err != nil {
		return backup.Record{}, fmt.Errorf("select finished backup: %w", err)
	}

	return backupFromRow(row)
}

// FailEndedBackups implements backup.Registry: it marks failed each running
// row whose operation ended failed or canceled, and appends the audit entry of
// each in the same transaction. The first read is outside the write, because a
// caller that waits for a backup asks often and most calls find nothing. The
// write checks each row again.
func (s *Store) FailEndedBackups(ctx context.Context, endedAt time.Time) ([]backup.ID, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	ended := db.ListEndedBackupsParams{Prefix: backup.OperationKeyPrefix, Kind: string(backup.OperationKind)}

	waiting, err := s.queries.ListEndedBackups(ctx, ended)
	if err != nil {
		return nil, fmt.Errorf("list ended backups: %w", err)
	}

	if len(waiting) == 0 {
		if minErr := s.inMinimumTx(ctx, func(*db.Queries) error { return nil }); minErr != nil {
			return nil, fmt.Errorf("fail ended backups: %w", minErr)
		}

		return nil, nil
	}

	var failed []backup.ID

	err = s.inMinimumTx(ctx, func(q *db.Queries) error {
		ids, listErr := q.ListEndedBackups(ctx, ended)
		if listErr != nil {
			return fmt.Errorf("list ended backups: %w", listErr)
		}

		var endErr error

		failed, endErr = failEndedRows(ctx, q, ids, endedAt)

		return endErr
	})
	if err != nil {
		return nil, fmt.Errorf("fail ended backups: %w", err)
	}

	return failed, nil
}

// failEndedRows ends each running row of ids as failed and appends its audit
// entry. It returns the IDs of the rows that it changed.
func failEndedRows(ctx context.Context, q *db.Queries, ids []string, endedAt time.Time) ([]backup.ID, error) {
	failure := backup.StoppedFailure()
	failed := make([]backup.ID, 0, len(ids))

	for _, id := range ids {
		n, err := q.FinishBackup(ctx, db.FinishBackupParams{
			State: string(backup.StateFailed), Error: failure.Text(), EndedAtMs: optionalMillis(endedAt), ID: id,
		})
		if err != nil {
			return nil, fmt.Errorf("finish backup: %w", err)
		}

		if n == 0 {
			continue
		}

		if _, err := appendAuditEntry(ctx, q, backup.FailedEntry(backup.ID(id), endedAt, failure)); err != nil {
			return nil, err
		}

		failed = append(failed, backup.ID(id))
	}

	return failed, nil
}

// LastGoodBackup implements backup.Registry.
func (s *Store) LastGoodBackup(ctx context.Context) (time.Time, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	at, err := s.queries.LastGoodBackup(
		ctx,
		db.LastGoodBackupParams{Prefix: backup.OperationKeyPrefix, Kind: string(backup.OperationKind)},
	)
	if err != nil {
		return time.Time{}, fmt.Errorf("select the last good backup: %w", err)
	}

	if at == 0 {
		return time.Time{}, nil
	}

	return codec.FromMillis(at), nil
}

// backupFromRow converts a backup row into a domain record. Unknown states
// report a corrupt row: every writer validates the state first.
func backupFromRow(row db.Backup) (backup.Record, error) {
	var endedAt time.Time

	if row.EndedAtMs.Valid {
		endedAt = codec.FromMillis(row.EndedAtMs.Int64)
	}

	return codec.FromBackupRow(codec.BackupRow{
		ID:          row.ID,
		State:       row.State,
		Target:      row.Target,
		Error:       row.Error,
		Attempt:     row.Attempt,
		StartedAtMs: row.StartedAtMs,
		EndedAtMs:   codec.OptionalMillis(endedAt),
	})
}

// optionalMillis encodes t as a nullable Unix millisecond column. The zero
// time is NULL: the row has no end time.
func optionalMillis(t time.Time) sql.NullInt64 {
	if t.IsZero() {
		return sql.NullInt64{Int64: 0, Valid: false}
	}

	return sql.NullInt64{Int64: codec.Millis(t), Valid: true}
}

// CheckCoverage implements backup.Coverage: it compares the column list of
// each table of backup.Tables and of backup.ControlTables with the columns
// that the schema holds for the table. A table without a list, a column that
// differs, or a live table in neither list fails with backup.ErrCoverage.
func (s *Store) CheckCoverage(ctx context.Context) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	lists := make(map[string][]string, len(backup.Tables)+len(backup.ControlTables)+len(backup.EmptiedTables))

	for _, spec := range sqliteBackupTables() {
		lists[spec.table] = spec.columns
	}

	for _, spec := range sqliteControlTables() {
		lists[spec.table] = spec.columns
	}

	for _, spec := range sqliteEmptiedTables() {
		lists[spec.table] = spec.columns
	}

	if err := s.checkListedTables(ctx, backup.Tables, lists, "backup"); err != nil {
		return err
	}

	if err := s.checkListedTables(ctx, backup.ControlTables, lists, "control"); err != nil {
		return err
	}

	if err := s.checkListedTables(ctx, backup.EmptiedTables, lists, "emptied"); err != nil {
		return err
	}

	if err := s.checkListedTables(ctx, backup.DerivedTables(), lists, "derived"); err != nil {
		return err
	}

	if err := s.checkNoUnknownTables(ctx, lists); err != nil {
		return err
	}

	return s.checkPortableColumns(ctx)
}

// checkListedTables checks the column lists of tables in one coverage list.
// The caller holds the store read lock.
func (s *Store) checkListedTables(
	ctx context.Context, tables []string, lists map[string][]string, kind string,
) error {
	for _, table := range tables {
		listed, ok := lists[table]
		if !ok {
			return fmt.Errorf("%s table %q has no column list: %w", kind, table, backup.ErrCoverage)
		}

		live, err := s.liveColumns(ctx, table)
		if err != nil {
			return err
		}

		if checkErr := backup.CheckColumns(table, listed, live); checkErr != nil {
			return checkErr
		}
	}

	return nil
}

// checkNoUnknownTables fails with ErrCoverage when the schema holds a data
// table in neither the backup nor the control list. The caller holds the
// store read lock.
func (s *Store) checkNoUnknownTables(ctx context.Context, lists map[string][]string) error {
	const query = `SELECT name FROM sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name NOT IN ('schema_migrations', 'audit_chain_state')
		ORDER BY name`

	rows, err := statementOf(query).query(ctx, s.conn)
	if err != nil {
		return fmt.Errorf("select schema tables: %w", err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	for rows.Next() {
		var table string

		if scanErr := rows.Scan(&table); scanErr != nil {
			return fmt.Errorf("scan schema table: %w", scanErr)
		}

		if _, ok := lists[table]; !ok {
			return fmt.Errorf("schema holds table %q in neither the backup nor the control list: %w",
				table, backup.ErrCoverage)
		}
	}

	if iterErr := rows.Err(); iterErr != nil {
		return fmt.Errorf("read schema tables: %w", iterErr)
	}

	return nil
}

// checkPortableColumns compares the portable spec with the live columns of each
// table, under the SQLite names of the portable columns. The export writes the
// spec, so the spec must match the schema (ADR 42, decisions 3 and 5).
func (s *Store) checkPortableColumns(ctx context.Context) error {
	for _, spec := range backup.PortableTables() {
		listed := make([]string, 0, len(spec.Columns))
		for _, column := range spec.Columns {
			listed = append(listed, sqliteColumnName(spec.Table, column.Name))
		}

		live, err := s.liveColumns(ctx, spec.Table)
		if err != nil {
			return err
		}

		if checkErr := backup.CheckColumns(spec.Table, listed, live); checkErr != nil {
			return checkErr
		}
	}

	return nil
}

// liveColumns returns the column names of table in schema order, read with
// pragma_table_info.
func (s *Store) liveColumns(ctx context.Context, table string) ([]string, error) {
	rows, err := statementOf(`SELECT name FROM pragma_table_info(?) ORDER BY cid`).query(ctx, s.conn, table)
	if err != nil {
		return nil, fmt.Errorf("read columns of table %q: %w", table, backup.ErrSchemaRead)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	var columns []string

	for rows.Next() {
		var name string

		if scanErr := rows.Scan(&name); scanErr != nil {
			return nil, fmt.Errorf("scan column of table %q: %w", table, backup.ErrSchemaRead)
		}

		columns = append(columns, name)
	}

	if iterErr := rows.Err(); iterErr != nil {
		return nil, fmt.Errorf("read columns of table %q: %w", table, backup.ErrSchemaRead)
	}

	return columns, nil
}

// SchemaTables implements backup.Inspector: the data tables the schema holds,
// read from the catalog, never from backup.Tables, so the conformance suite
// fails while the two differ. It excludes bookkeeping (schema_migrations
// and audit_chain_state, the chain state of this installation)
// and SQLite internals.
func (s *Store) SchemaTables(ctx context.Context) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	const query = `SELECT name FROM sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name NOT IN ('schema_migrations', 'audit_chain_state')
		ORDER BY name`

	rows, err := statementOf(query).query(ctx, s.conn)
	if err != nil {
		return nil, fmt.Errorf("select schema tables: %w", err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	out := []string{}

	for rows.Next() {
		var name string

		if scanErr := rows.Scan(&name); scanErr != nil {
			return nil, fmt.Errorf("scan schema table: %w", scanErr)
		}

		out = append(out, name)
	}

	if iterErr := rows.Err(); iterErr != nil {
		return nil, fmt.Errorf("read schema tables: %w", iterErr)
	}

	return out, nil
}

// keepStaged makes temp the staging area, discarding the previous one. A failed
// discard returns the error and keeps the new file out of the staging area.
//
// Defense in depth: the steps of a stage stop when its context ends. This
// check stays so that a stage that outlives Close cannot keep a file that no
// store removes. It does not rely on those steps.
func (s *Store) keepStaged(ctx context.Context, temp string) error {
	s.stagingMu.Lock()
	defer s.stagingMu.Unlock()

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("keep the staged file: %w", err)
	}

	if s.stagingPath != "" {
		if err := removeSnapshotErr(s.stagingPath); err != nil {
			return fmt.Errorf("discard previous staging area: %w", err)
		}
	}

	s.stagingPath = temp

	return nil
}

// DiscardStaging implements backup.CheckStore: it removes the staged restore file,
// if any. It leaves the live database unchanged. A failed remove returns the
// error and retains the staging area for retry, matching the PostgreSQL
// adapter.
func (s *Store) DiscardStaging(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("discard staging area: %w", err)
	}

	s.stagingMu.Lock()
	defer s.stagingMu.Unlock()

	if s.stagingPath == "" {
		return nil
	}

	if err := removeSnapshotErr(s.stagingPath); err != nil {
		return fmt.Errorf("discard staging area: %w", err)
	}

	s.stagingPath = ""

	return nil
}

// PeekPortableKey implements backup.KeyPeeker: it reads one data key of
// wrapperID from the secret_keys file of a portable backup (ADR 42).
func (s *Store) PeekPortableKey(
	ctx context.Context, open backup.PortableOpener, file backup.PortableFile, wrapperID string,
) (secret.WrappedKey, error) {
	return codec.PeekPortableSecretKey(ctx, open, file, wrapperID)
}

// PeekPortableInstallationKey implements backup.InstallationKeyPeeker: it
// reads one installation key of wrapperID from the installation_secret_keys
// file of a portable backup.
func (s *Store) PeekPortableInstallationKey(
	ctx context.Context, open backup.PortableOpener, file backup.PortableFile, wrapperID string,
) (secret.WrappedKey, error) {
	return codec.PeekPortableInstallationKey(ctx, open, file, wrapperID)
}

// VisitPortableItemKeys implements backup.KeyPeeker: it reads the item key
// records of a backup without loading it into the store.
func (s *Store) VisitPortableItemKeys(
	ctx context.Context, open backup.PortableOpener, files []backup.PortableFile, wrapperID string,
	visit func(ns namespace.ID, record secret.ItemKey),
) error {
	return codec.VisitPortableItemKeys(ctx, open, files, wrapperID, visit)
}

// capture copies the database into a new file with VACUUM INTO and returns
// its path. The target must not exist, so it reserves a new name first. The
// caller removes the file.
func (s *Store) capture(ctx context.Context) (string, error) {
	snap, err := snapshotPath(filepath.Dir(s.path))
	if err != nil {
		return "", err
	}

	vacuum := "VACUUM INTO " + quoteLiteral(vacuumTarget(snap, snap))

	if _, err := statementOf(vacuum).exec(ctx, s.conn); err != nil {
		removeSnapshot(snap)

		return "", fmt.Errorf("capture backup snapshot: %w", err)
	}

	return snap, nil
}

// swapDatabaseLocked replaces the destination file with the staged file with
// the store lock already held: the
// keep-access apply holds the write lock from the live snapshot through the
// swap, so it swaps without taking the lock again. The fence transaction
// already copied the control tables into the staged file, so the rename
// keeps the live control rows with no further copy.
func (s *Store) swapDatabaseLocked(ctx context.Context, temp string) error {
	// Defense in depth: snapshotPath makes the staged file with mode 0600 and
	// openDatabase checks the live file after the move. This check stays so
	// that a staged file with a wider mode never becomes the live database.
	// It runs before the connection closes, so a refused swap leaves the live
	// connection untouched.
	if err := checkPrivateFiles(databaseFiles(temp)...); err != nil {
		return err
	}

	// The last point where the end of ctx stops the swap: after the close, the
	// swap goes on to an open database.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("swap the database: %w", err)
	}

	if err := s.closer.close(s.conn); err != nil {
		reopenErr := s.reopenDatabase(ctx)

		return errors.Join(fmt.Errorf("close database for restore: %w", err), reopenErr)
	}

	for _, name := range []string{s.path + "-wal", s.path + "-shm"} {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			reopenErr := s.reopenDatabase(ctx)
			return errors.Join(fmt.Errorf("remove write-ahead log: %w", err), reopenErr)
		}
	}

	if err := s.renameSwapped(ctx, temp); err != nil {
		renameErr := fmt.Errorf("move restored database into place: %w", err)
		reopenErr := s.reopenDatabase(ctx)

		return errors.Join(renameErr, reopenErr)
	}

	return s.reopenDatabase(ctx)
}

// renameSwapped renames the staged file temp over the live database file.
func (s *Store) renameSwapped(ctx context.Context, temp string) error {
	if s.swapBeforeRenameHook != nil {
		if err := s.swapBeforeRenameHook(ctx); err != nil {
			return err
		}
	}

	if err := os.Rename(temp, s.path); err != nil {
		return fmt.Errorf("rename the staged file: %w", err)
	}

	return nil
}

// reopenLimit is the longest time of one open of reopenDatabase. It is longer
// than the busy timeout, the longest wait of one statement for a lock of the
// database.
const reopenLimit = 30 * time.Second

// reopenDatabase opens the store on its current path after the swap closed the
// connection: the restored file after the rename, or the old file after a
// failure before it. Without this open, each later call of the store fails
// until a restart. So the end of ctx, for example a lost claim or a stop of the
// server, does not stop the open. The open has its own limit. The caller holds
// the store lock.
func (s *Store) reopenDatabase(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reopenLimit)
	defer cancel()

	conn, wide, err := openDatabase(ctx, s.path, nil, s.widePolicy(), s.logger)
	if err != nil {
		return err
	}

	s.conn = conn
	s.queries = db.New(conn)

	// The reopened files get a mode again, so warn again for each wide file.
	s.warnWideFiles(ctx, wide)

	return nil
}

// checkRestoreFile opens the staged file, checks its integrity, reads its
// summary, and compares the schema version and the row counts with the
// manifest. It returns the summary of what the swap will load.
func checkRestoreFile(ctx context.Context, path string, check portableCheck) (backup.Summary, error) {
	want := check.want

	conn, err := openSnapshot(ctx, path)
	if err != nil {
		return backup.Summary{}, fmt.Errorf("check staged backup: %w", corrupt(err))
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	if integrityErr := checkIntegrity(ctx, conn); integrityErr != nil {
		return backup.Summary{}, fmt.Errorf("check staged backup: %w", corrupt(integrityErr))
	}

	if keysErr := checkForeignKeys(ctx, conn); keysErr != nil {
		return backup.Summary{}, fmt.Errorf("check staged backup: %w", corrupt(keysErr))
	}

	if sealedErr := checkSealedStateVersions(ctx, conn); sealedErr != nil {
		return backup.Summary{}, fmt.Errorf("check staged backup: %w", sealedErr)
	}

	if rowsErr := checkStagedRows(ctx, conn, check.restoreAt); rowsErr != nil {
		return backup.Summary{}, fmt.Errorf("check staged backup: %w", rowsErr)
	}

	if rowsErr := checkStagedClassifications(ctx, conn, check.live); rowsErr != nil {
		return backup.Summary{}, fmt.Errorf("check staged backup: %w", rowsErr)
	}

	sum, err := summarizeConn(ctx, conn)
	if err != nil {
		return backup.Summary{}, fmt.Errorf("check staged backup: %w", corrupt(err))
	}

	if sum.SchemaVersion != want.SchemaVersion {
		return backup.Summary{}, fmt.Errorf(
			"staged backup schema version %d differs from manifest %d: %w",
			sum.SchemaVersion,
			want.SchemaVersion,
			backup.ErrCorrupt,
		)
	}

	if err := checkRowCounts(sum.RowCounts, want.RowCounts); err != nil {
		return backup.Summary{}, err
	}

	return sum, nil
}

// checkRowCounts compares loaded row counts with the manifest. A count that
// differs, a table the backup list does not know, or a table the manifest
// omits reports corruption: an omitted empty table cannot slip through the
// count check, matching the PostgreSQL adapter.
func checkRowCounts(loaded, want map[string]int64) error {
	for _, table := range backup.Tables {
		if _, ok := want[table]; !ok {
			return fmt.Errorf("import manifest omits table %q: %w", table, backup.ErrCorrupt)
		}

		if loaded[table] != want[table] {
			return fmt.Errorf(
				"import row counts %v differ from manifest %v: %w",
				loaded,
				want,
				backup.ErrCorrupt,
			)
		}
	}

	for table := range want {
		if !slices.Contains(backup.Tables, table) {
			return fmt.Errorf("import manifest names unknown table %q: %w", table, backup.ErrCorrupt)
		}
	}

	return nil
}

// checkForeignKeys runs PRAGMA foreign_key_check on the staged database: any
// row reports a child row without its parent. A valid backup never reports
// one: the live database enforces its foreign keys on every write.
func checkForeignKeys(ctx context.Context, conn *sql.DB) error {
	rows, err := statementOf(`PRAGMA foreign_key_check`).query(ctx, conn)
	if err != nil {
		return fmt.Errorf("check backup foreign keys: %w", err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	tables := []string{}

	for rows.Next() {
		var (
			table  string
			rowid  int64
			parent string
			index  int64
		)

		if scanErr := rows.Scan(&table, &rowid, &parent, &index); scanErr != nil {
			return fmt.Errorf("read backup foreign keys: %w", scanErr)
		}

		if !slices.Contains(tables, table) {
			tables = append(tables, table)
		}
	}

	if iterErr := rows.Err(); iterErr != nil {
		return fmt.Errorf("read backup foreign keys: %w", iterErr)
	}

	if len(tables) > 0 {
		return fmt.Errorf("backup breaks foreign keys of %q: %w", tables, backup.ErrCorrupt)
	}

	return nil
}

// checkStagedRows checks the rows of the staged database with the rules of
// the store: the namespace IDs, the owned rows, the tag values, the grants and the
// memberships of principals of a namespace, the feature rows and the hash
// chain of the audit log.
func checkStagedRows(ctx context.Context, conn *sql.DB, restoreAt time.Time) error {
	if idsErr := checkStagedNamespaceIDs(ctx, conn); idsErr != nil {
		return idsErr
	}

	if ownedErr := checkStagedOwnedRows(ctx, conn, restoreAt); ownedErr != nil {
		return ownedErr
	}

	if tagsErr := checkStagedStackTags(ctx, conn); tagsErr != nil {
		return tagsErr
	}

	if err := checkStagedHousekeepingPrincipals(ctx, conn); err != nil {
		return err
	}

	if idErr := checkStagedGrantIDs(ctx, conn); idErr != nil {
		return idErr
	}

	if grantErr := checkStagedNamespacePrincipalGrants(ctx, conn); grantErr != nil {
		return grantErr
	}

	if memberErr := checkStagedNamespacePrincipalMemberships(ctx, conn); memberErr != nil {
		return memberErr
	}

	if memberErr := checkStagedHousekeepingMemberships(ctx, conn); memberErr != nil {
		return memberErr
	}

	if featureErr := checkStagedFeatureRows(ctx, conn, restoreAt); featureErr != nil {
		return featureErr
	}

	return checkStagedAuditChain(ctx, conn)
}

// checkStagedNamespaceIDs refuses a staged backup with a namespace whose ID is
// not a valid namespace ID. It returns ErrCorrupt.
func checkStagedNamespaceIDs(ctx context.Context, conn *sql.DB) error {
	rows, err := statementOf(`SELECT name, id FROM namespaces`).query(ctx, conn)
	if err != nil {
		return fmt.Errorf("read staged namespaces: %w", backup.ErrExportRead)
	}

	defer func() {
		_ = rows.Close() //nolint:errcheck // Read-only check handle.
	}()

	for rows.Next() {
		var name, id string

		if scanErr := rows.Scan(&name, &id); scanErr != nil {
			return fmt.Errorf("read staged namespaces: %w", backup.ErrExportRead)
		}

		if _, parseErr := namespace.ParseID(id); parseErr != nil {
			return fmt.Errorf("staged namespace %q has an invalid ID: %w: %w", name, parseErr, backup.ErrCorrupt)
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged namespaces: %w", backup.ErrExportRead)
	}

	return nil
}

// checkSealedStateVersions refuses a staged backup with a state version that
// is not sealed: every stored version is sealed, so an import with a plain
// row fails instead of serving plain state.
func checkSealedStateVersions(ctx context.Context, conn *sql.DB) error {
	const query = `SELECT EXISTS(SELECT 1 FROM state_versions WHERE sealed = 0)`

	var unsealed bool

	if err := statementOf(query).queryRow(ctx, conn).Scan(&unsealed); err != nil {
		return fmt.Errorf("read staged state versions: %w", backup.ErrExportRead)
	}

	if unsealed {
		return fmt.Errorf("import holds an unsealed state version: %w", workspace.ErrUnsealedState)
	}

	return nil
}

// checkStagedBlobs compares the blob references of the staged data with the
// manifest: the staged data must name exactly the keys of the manifest with
// the same sealed flags. Unsealed entries also match in size and checksum;
// sealed entries name sealed stored bytes in the manifest, so only the key
// and the flag match.
func checkStagedBlobs(staged, want []backup.BlobRef) error {
	byKey := func(a, b backup.BlobRef) int { return strings.Compare(a.Key, b.Key) }

	ordered := slices.Clone(staged)
	slices.SortFunc(ordered, byKey)

	wanted := slices.Clone(want)
	slices.SortFunc(wanted, byKey)

	same := func(a, b backup.BlobRef) bool {
		if a.Key != b.Key || a.Sealed != b.Sealed {
			return false
		}

		return a.Sealed || (a.Size == b.Size && a.MD5 == b.MD5)
	}

	if !slices.EqualFunc(ordered, wanted, same) {
		return fmt.Errorf(
			"staged backup names %d blob references, the manifest names %d: %w",
			len(ordered),
			len(wanted),
			backup.ErrCorrupt,
		)
	}

	return nil
}

// checkIntegrity runs PRAGMA integrity_check: exactly one row holding "ok".
func checkIntegrity(ctx context.Context, conn *sql.DB) error {
	rows, err := statementOf(`PRAGMA integrity_check`).query(ctx, conn)
	if err != nil {
		return fmt.Errorf("check backup integrity: %w", err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	messages := []string{}

	for rows.Next() {
		var message string

		if scanErr := rows.Scan(&message); scanErr != nil {
			return fmt.Errorf("read backup integrity: %w", scanErr)
		}

		messages = append(messages, message)
	}

	if iterErr := rows.Err(); iterErr != nil {
		return fmt.Errorf("read backup integrity: %w", iterErr)
	}

	if len(messages) != 1 || messages[0] != "ok" {
		return fmt.Errorf("backup integrity check reports %q: %w", messages, backup.ErrCorrupt)
	}

	return nil
}

// summarizeFile opens the snapshot file at path and returns its summary.
func summarizeFile(ctx context.Context, path string) (backup.Summary, error) {
	conn, err := openSnapshot(ctx, path)
	if err != nil {
		return backup.Summary{}, err
	}

	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	return summarizeConn(ctx, conn)
}

// openSnapshot opens a snapshot file read-only: the VACUUM INTO copy or the
// staged restore file, never the live database.
func openSnapshot(ctx context.Context, path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve snapshot path: %w", err)
	}

	query := url.Values{}
	query.Set(dsnModeKey, "ro")
	query.Set("modeof", abs)
	query.Add("_pragma", "query_only(on)")
	query.Add("_pragma", "busy_timeout(10000)")

	dsn := (&url.URL{Scheme: fileScheme, Path: abs, RawQuery: encodeDSNQuery(query)}).String()

	conn, err := openPrivate(dsn, abs)
	if err != nil {
		return nil, fmt.Errorf("open backup snapshot: %w", err)
	}

	if pingErr := conn.PingContext(ctx); pingErr != nil {
		return nil, errors.Join(fmt.Errorf("open backup snapshot: %w", pingErr), conn.Close())
	}

	return conn, nil
}

// summarizeConn reads the backup summary of an open database: the dialect,
// the schema version, the primary installations, the wrapper IDs, the row count of
// each table in backup.Tables, the blob references, and the registry file
// entries of each namespace. Callers pass a
// snapshot, never the live database, so the counts and the references
// describe one consistent view.
func summarizeConn(ctx context.Context, conn *sql.DB) (backup.Summary, error) {
	version, err := schemaVersion(ctx, conn)
	if err != nil {
		return backup.Summary{}, err
	}

	installations, err := stringColumn(
		ctx,
		conn,
		`SELECT DISTINCT primary_installation FROM namespaces ORDER BY primary_installation`,
	)
	if err != nil {
		return backup.Summary{}, err
	}

	wrappers, err := stringColumn(
		ctx,
		conn,
		`SELECT wrapper_id FROM secret_keys UNION SELECT wrapper_id FROM installation_secret_keys
		UNION SELECT wrapper_id FROM item_keys WHERE shredded_at_ms = 0 ORDER BY wrapper_id`,
	)
	if err != nil {
		return backup.Summary{}, err
	}

	counts := make(map[string]int64, len(backup.Tables))

	for _, table := range backup.Tables {
		n, countErr := countRows(ctx, conn, table)
		if countErr != nil {
			return backup.Summary{}, countErr
		}

		counts[table] = n
	}

	refs, err := blobRefs(ctx, conn)
	if err != nil {
		return backup.Summary{}, err
	}

	return backup.Summary{
		LeftOutJobs:          backup.LeftOutJobs{Count: 0, Jobs: nil},
		Dialect:              backup.DialectSQLite,
		PrimaryInstallations: installations,
		WrapperIDs:           wrappers,
		RowCounts:            counts,
		Blobs:                refs.Refs,
		RegistryFiles:        refs.RegistryFiles,
		Unverified:           refs.Unverified,
		SchemaVersion:        int(version),
	}, nil
}

// schemaVersion returns the highest applied migration version.
func schemaVersion(ctx context.Context, conn *sql.DB) (int64, error) {
	const query = `SELECT COALESCE(MAX(version), 0) FROM schema_migrations`

	var version int64

	if err := statementOf(query).queryRow(ctx, conn).Scan(&version); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}

	return version, nil
}

// stringColumn runs a fixed single-column query and returns every value,
// never nil.
func stringColumn(ctx context.Context, conn *sql.DB, query string) ([]string, error) {
	rows, err := statementOf(query).query(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("read backup summary: %w", err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	out := []string{}

	for rows.Next() {
		var value string

		if scanErr := rows.Scan(&value); scanErr != nil {
			return nil, fmt.Errorf("read backup summary: %w", scanErr)
		}

		out = append(out, value)
	}

	if iterErr := rows.Err(); iterErr != nil {
		return nil, fmt.Errorf("read backup summary: %w", iterErr)
	}

	return out, nil
}

// countRows returns the row count of one backup table. The table comes from
// backup.Tables, never from outside input.
func countRows(ctx context.Context, conn *sql.DB, table string) (int64, error) {
	var n int64

	if err := statementOf(`SELECT COUNT(*) FROM "`+table+`"`).queryRow(ctx, conn).Scan(&n); err != nil {
		return 0, fmt.Errorf("count rows of %s: %w", table, err)
	}

	return n, nil
}

// blobRefs reads the blob references of a snapshot: the content key, size and
// MD5 of every finalized state version that names content, with the blob key, size and
// MD5 of every checkpoint kept in blobs and every journal batch, and the wrapped key blob of every item key that is not
// shredded, with the blobs of job plans, of job log chunks and of registry
// releases (see addStoredBlobRefs), ordered by key. Size and MD5 stay
// those of the plain bytes, as the state version stores them; sealed versions
// mark their references sealed, so the backup opens them to check and stores
// the sealed bytes. A pending version has no committed content, so the backup
// leaves pending rows out. The registry file entries of each namespace travel
// with the references, so the manifest can name each copied file by its
// SHA-256 content key.
func blobRefs(ctx context.Context, conn *sql.DB) (blobrefs.BackupRefs, error) {
	const query = `SELECT content_key, size, md5, sealed FROM state_versions WHERE content_key <> '' AND status = 'finalized'
		UNION ALL
		SELECT blob_key AS content_key, blob_size AS size, blob_md5 AS md5, 0 AS sealed FROM checkpoints
		UNION ALL
		SELECT blob_key AS content_key, size AS size, md5 AS md5, 0 AS sealed FROM update_journal
		UNION ALL
		SELECT 'namespaces/' || namespace_id || '/item-keys/' || id || '/v' || CAST(blob_version AS TEXT)
			|| '-' || blob_attempt AS content_key,
			blob_size AS size, blob_md5 AS md5, 0 AS sealed FROM item_keys WHERE shredded_at_ms = 0
		ORDER BY content_key`

	rows, err := statementOf(query).query(ctx, conn)
	if err != nil {
		return blobrefs.BackupRefs{}, fmt.Errorf("read backup blob references: %w", err)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	out := []backup.BlobRef{}

	for rows.Next() {
		var (
			key    string
			size   int64
			raw    []byte
			sealed bool
		)

		if scanErr := rows.Scan(&key, &size, &raw, &sealed); scanErr != nil {
			return blobrefs.BackupRefs{}, fmt.Errorf("read backup blob references: %w", scanErr)
		}

		if len(raw) != md5.Size {
			return blobrefs.BackupRefs{}, fmt.Errorf(
				"%w: blob with key %q has an MD5 of %d bytes",
				codec.ErrCorruptRow,
				key,
				len(raw),
			)
		}

		var sum [md5.Size]byte

		copy(sum[:], raw)
		out = append(out, backup.BlobRef{MD5: sum, Key: key, Size: size, Sealed: sealed})
	}

	if iterErr := rows.Err(); iterErr != nil {
		return blobrefs.BackupRefs{}, fmt.Errorf("read backup blob references: %w", iterErr)
	}

	// The collector starts with the references of the query above, so all
	// references stay in one slice and the sort below orders it in place.
	collector := blobrefs.NewCollector(out)
	if addErr := addStoredBlobRefs(ctx, conn, collector); addErr != nil {
		return blobrefs.BackupRefs{}, addErr
	}

	gathered := collector.BackupRefs()
	slices.SortFunc(gathered.Refs, func(a, b backup.BlobRef) int { return strings.Compare(a.Key, b.Key) })

	return gathered, nil
}

// snapshotPath reserves a new file in dir for a VACUUM INTO target or a staged
// database and returns its path. It makes an empty file with mode 0600 and
// keeps it: VACUUM INTO accepts an empty target, and SQLite gives the -wal and
// -shm files of a database the mode of the database file. A name with no file
// would get the default mode of the process, which the umask often leaves at
// 0644.
func snapshotPath(dir string) (string, error) {
	f, err := os.CreateTemp(dir, "dustpan-backup-*.db")
	if err != nil {
		return "", fmt.Errorf("reserve snapshot file: %w", err)
	}

	name := f.Name()

	// CreateTemp makes the file with mode 0600. The explicit change keeps that
	// true if the standard library changes, and it checks the mode after the
	// create.
	if err := f.Chmod(databaseFileMode); err != nil {
		return "", fmt.Errorf("reserve snapshot file: %w", errors.Join(err, f.Close(), os.Remove(name)))
	}

	if err := f.Close(); err != nil {
		return "", fmt.Errorf("reserve snapshot file: %w", errors.Join(err, os.Remove(name)))
	}

	return name, nil
}

// removeSnapshot removes a snapshot file with its WAL and journal sidecars, if
// present, and its guard file when no store holds it.
func removeSnapshot(path string) {
	for _, name := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		_ = os.Remove(name) //nolint:errcheck // Best-effort cleanup of scratch files.
	}

	// The cleanup is best effort, as for the files above: a guard file that
	// stays holds no data.
	if removeFreeGuard(path) != nil {
		return
	}
}

// removeSnapshotErr removes a snapshot file with its WAL sidecars, and its
// guard file when no store holds it. A missing file is not an error, so
// discarding an already-removed staging area succeeds; any other remove
// error reports and the caller retains the path for retry.
func removeSnapshotErr(path string) error {
	var errs []error

	for _, name := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}

	if err := removeFreeGuard(path); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

// vacuumTarget answers the URI of a VACUUM INTO target at path. The modeof
// parameter gives the target file and its rollback journal the mode of the
// file at modeOf, so no file of the copy is open to group or other users while
// SQLite writes it. Without it, SQLite makes a new file with the default mode
// of the process, and the private VFS refuses such a file.
func vacuumTarget(path, modeOf string) string {
	return (&url.URL{
		Scheme: fileScheme, Path: path, RawQuery: encodeDSNQuery(url.Values{"modeof": {modeOf}}),
	}).String()
}

// quoteLiteral quotes s as a SQL string literal. VACUUM INTO takes no bound
// parameter, so the snapshot path reaches it as a literal.
func quoteLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// corrupt wraps a staged-backup failure as ErrCorrupt, keeping the cause.
func corrupt(err error) error {
	return errors.Join(err, backup.ErrCorrupt)
}

// createBackupConflict answers why CreateBackup inserted no row: the ID is
// taken (ErrAlreadyExists), or the unique index on running backups refused a
// second running backup (ErrAlreadyRunning).
func (s *Store) createBackupConflict(ctx context.Context, id backup.ID) error {
	return backupConflict(ctx, s.queries, id)
}

// backupConflict is createBackupConflict for the queries of one transaction.
func backupConflict(ctx context.Context, q *db.Queries, id backup.ID) error {
	_, err := q.GetBackup(ctx, id.String())
	if err == nil {
		return backup.ErrAlreadyExists
	}

	if errors.Is(err, sql.ErrNoRows) {
		return backup.ErrAlreadyRunning
	}

	return fmt.Errorf("select backup: %w", err)
}

// checkStagedFeatureRows checks the rows of the staged features that have rules
// of their own: the drift results, the change orders, the unit settings, the registry, the Git host connections,
// the notification sinks, the triggers, the self-service blueprints and requests, the trust rules, the
// agent records and sponsors, the break-glass reviews, the sweep targets and the sweeps.
func checkStagedFeatureRows(ctx context.Context, conn *sql.DB, restoreAt time.Time) error {
	if err := checkStagedDriftAndChangeOrders(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedJobsAndHolds(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedUnitSettings(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedRegistry(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedGitHost(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedSinks(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedNotifications(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedTriggers(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedSelfService(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedTrustAndAgentRecords(ctx, conn, restoreAt); err != nil {
		return err
	}

	if err := checkStagedBreakGlassAndUnmanaged(ctx, conn); err != nil {
		return err
	}

	return checkStagedShredsAndForgeLinks(ctx, conn)
}

// checkStagedShredsAndForgeLinks checks the staged records of the purges and
// the redactions, and the staged links to a Git host.
func checkStagedShredsAndForgeLinks(ctx context.Context, conn *sql.DB) error {
	if err := checkStagedShreds(ctx, conn); err != nil {
		return err
	}

	return checkStagedForgeLinks(ctx, conn)
}

// checkStagedTrustAndAgentRecords checks the rows of the staged trust rules,
// of the agent records and their sponsors, and of the probe ledger.
func checkStagedTrustAndAgentRecords(ctx context.Context, conn *sql.DB, restoreAt time.Time) error {
	if err := checkStagedTrustRules(ctx, conn, restoreAt); err != nil {
		return err
	}

	if err := checkStagedAgentRecords(ctx, conn); err != nil {
		return err
	}

	if err := checkStagedProbeUsage(ctx, conn); err != nil {
		return err
	}

	return checkStagedAgentKey(ctx, conn)
}

// checkStagedBreakGlassAndUnmanaged checks the rows of the staged break-glass
// reviews and of the unmanaged resource sweeps.
func checkStagedBreakGlassAndUnmanaged(ctx context.Context, conn *sql.DB) error {
	if err := checkStagedBreakGlassReviews(ctx, conn); err != nil {
		return err
	}

	return checkStagedUnmanaged(ctx, conn)
}
