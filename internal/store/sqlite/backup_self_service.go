package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/store/selfservicestore"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// sqliteSelfServiceBackupTables holds the backup columns of the tables of self-service
// blueprints and requests, in the order of backup.Tables.
func sqliteSelfServiceBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: "self_service_blueprints",
			columns: []string{
				backupColNamespaceID, backupColName, "draft_version", "draft_json", "draft_updated_at_ms",
			},
		},
		{
			table: "self_service_blueprint_versions",
			columns: []string{
				backupColNamespaceID,
				backupColName,
				backupColNumber,
				"draft_version",
				"document_json",
				"expr_version",
				"published_by",
				"published_at_ms",
				"retired",
			},
		},
		{
			table: "self_service_requests",
			columns: []string{
				"id",
				backupColNamespaceID,
				backupColBlueprint,
				backupColName,
				"home_json",
				"ensure",
				"unit_name",
				backupColUnitTool,
				backupColUnitID,
				"quota_scopes_json",
				"last_revision",
				"applied_revision",
				backupColVersion,
				backupColCreatedAtMs,
				backupColUpdatedAtMs,
			},
		},
		{
			table: "self_service_revisions",
			columns: []string{
				backupColRequestID,
				backupColNumber,
				"origin",
				backupColState,
				"operation",
				"blueprint_version",
				"git_commit",
				backupColJobID,
				"job_version",
				"submitted_by",
				"agent",
				backupColReason,
				backupColReservationID,
				"deadline_at_ms",
				"document_json",
				"record_json",
				backupColCreatedAtMs,
				backupColUpdatedAtMs,
			},
		},
	}
}

// checkStagedSelfService checks the rows of the staged self-service tables.
func checkStagedSelfService(ctx context.Context, conn *sql.DB) error {
	if err := checkStagedSelfServiceBlueprints(ctx, conn); err != nil {
		return err
	}

	return checkStagedSelfServiceRequests(ctx, conn)
}

// checkStagedSelfServiceBlueprints checks each draft and each published version of
// a staged backup with the rules of a stored blueprint. A row that fails makes
// the backup corrupt, so a restore never brings in a blueprint that the server
// would not serve. It returns backup.ErrCorrupt.
//
// Defense in depth: the store checks a row again when it reads it. This check
// stays so that a bad row fails the restore and does not wait for a reader.
func checkStagedSelfServiceBlueprints(ctx context.Context, conn *sql.DB) error {
	if err := checkStagedSelfServiceDrafts(ctx, conn); err != nil {
		return err
	}

	return checkStagedSelfServiceVersions(ctx, conn)
}

func checkStagedSelfServiceDrafts(ctx context.Context, conn *sql.DB) error {
	const query = `SELECT n.name, b.name, b.draft_json
FROM self_service_blueprints AS b LEFT JOIN namespaces AS n ON n.id = b.namespace_id`

	rows, err := statementOf(query).query(ctx, conn)
	if err != nil {
		return fmt.Errorf("read staged blueprints: %w", backup.ErrExportRead)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	for rows.Next() {
		var (
			ns   sql.NullString
			name string
			doc  string
		)

		if scanErr := rows.Scan(&ns, &name, &doc); scanErr != nil {
			return fmt.Errorf("read staged blueprints: %w", backup.ErrExportRead)
		}

		// A blueprint of a namespace that the backup does not hold is corrupt.
		// The LEFT JOIN keeps such a row in the result, and the NULL name fails it.
		if !ns.Valid {
			return fmt.Errorf("staged blueprint %q has no namespace: %w", name, backup.ErrCorrupt)
		}

		ref := selfservice.BlueprintRef{Namespace: namespace.Name(ns.String), Name: name}
		if _, draftErr := selfservicestore.Draft(ref, doc); draftErr != nil {
			return fmt.Errorf("staged blueprint %q is not valid: %w: %w", name, draftErr, backup.ErrCorrupt)
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged blueprints: %w", backup.ErrExportRead)
	}

	return nil
}

func checkStagedSelfServiceVersions(ctx context.Context, conn *sql.DB) error {
	const query = `SELECT n.name, v.name, v.number, v.draft_version, v.document_json, v.expr_version, v.published_by,
v.published_at_ms, v.retired
FROM self_service_blueprint_versions AS v LEFT JOIN namespaces AS n ON n.id = v.namespace_id`

	rows, err := statementOf(query).query(ctx, conn)
	if err != nil {
		return fmt.Errorf("read staged blueprint versions: %w", backup.ErrExportRead)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	for rows.Next() {
		var (
			ns  sql.NullString
			row selfservicestore.VersionRow
		)

		scanErr := rows.Scan(
			&ns,
			&row.Name,
			&row.Number,
			&row.DraftVersion,
			&row.DocumentJSON,
			&row.ExprVersion,
			&row.PublishedBy,
			&row.PublishedAtMs,
			&row.Retired,
		)
		if scanErr != nil {
			return fmt.Errorf("read staged blueprint versions: %w", backup.ErrExportRead)
		}

		if !ns.Valid {
			return fmt.Errorf("staged blueprint version %q has no namespace: %w", row.Name, backup.ErrCorrupt)
		}

		row.Namespace = ns.String

		if _, verErr := selfservicestore.Version(row); verErr != nil {
			return fmt.Errorf("staged blueprint version %q is not valid: %w: %w", row.Name, verErr, backup.ErrCorrupt)
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged blueprint versions: %w", backup.ErrExportRead)
	}

	return nil
}

// checkStagedSelfServiceRequests checks each request and each revision of a staged
// backup with the rules of a stored row. A row that fails makes the backup
// corrupt, so a restore never brings in a request that the server would not
// serve. It returns backup.ErrCorrupt.
//
// Defense in depth: the store checks a row again when it reads it. This check
// stays so that a bad row fails the restore and does not wait for a reader.
func checkStagedSelfServiceRequests(ctx context.Context, conn *sql.DB) error {
	if err := checkStagedSelfServiceRequestRows(ctx, conn); err != nil {
		return err
	}

	return checkStagedSelfServiceRevisions(ctx, conn)
}

func checkStagedSelfServiceRequestRows(ctx context.Context, conn *sql.DB) error {
	const query = `SELECT n.name, v.number,
r.id, r.blueprint, r.name, r.home_json, r.ensure, r.unit_name, r.unit_tool, r.unit_id,
r.quota_scopes_json, r.last_revision, r.applied_revision, r.version, r.created_at_ms,
r.updated_at_ms
FROM self_service_requests AS r
LEFT JOIN namespaces AS n ON n.id = r.namespace_id
LEFT JOIN self_service_revisions AS v ON v.request_id = r.id AND v.number = r.last_revision`

	rows, err := statementOf(query).query(ctx, conn)
	if err != nil {
		return fmt.Errorf("read staged self-service requests: %w", backup.ErrExportRead)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	for rows.Next() {
		var (
			ns   sql.NullString
			last sql.NullInt64
			row  selfservicestore.RequestRow
		)

		scanErr := rows.Scan(
			&ns,
			&last,
			&row.ID,
			&row.Blueprint,
			&row.Name,
			&row.HomeJSON,
			&row.Ensure,
			&row.UnitName,
			&row.UnitTool,
			&row.UnitID,
			&row.QuotaScopesJSON,
			&row.LastRevision,
			&row.AppliedRevision,
			&row.Version,
			&row.CreatedAtMs,
			&row.UpdatedAtMs,
		)
		if scanErr != nil {
			return fmt.Errorf("read staged self-service requests: %w", backup.ErrExportRead)
		}

		// The LEFT JOINs keep a request with no namespace or with no last
		// revision in the result, and the NULL value fails it.
		if !ns.Valid || !last.Valid {
			return fmt.Errorf("staged self-service request %q has no namespace or no last revision: %w",
				row.ID, backup.ErrCorrupt)
		}

		row.Namespace = ns.String

		if _, reqErr := selfservicestore.Request(&row); reqErr != nil {
			return fmt.Errorf("staged self-service request is not valid: %w: %w", reqErr, backup.ErrCorrupt)
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged self-service requests: %w", backup.ErrExportRead)
	}

	return nil
}

func checkStagedSelfServiceRevisions(ctx context.Context, conn *sql.DB) error {
	const query = `SELECT n.name, r.blueprint, r.name, r.last_revision,
v.request_id, v.number, v.origin, v.state, v.operation, v.blueprint_version, v.git_commit,
v.job_id, v.job_version, v.submitted_by, v.agent, v.reason, v.reservation_id,
v.deadline_at_ms, v.document_json, v.record_json, v.created_at_ms, v.updated_at_ms
FROM self_service_revisions AS v
LEFT JOIN self_service_requests AS r ON r.id = v.request_id
LEFT JOIN namespaces AS n ON n.id = r.namespace_id`

	rows, err := statementOf(query).query(ctx, conn)
	if err != nil {
		return fmt.Errorf("read staged self-service revisions: %w", backup.ErrExportRead)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	for rows.Next() {
		var (
			ns, blueprint, name sql.NullString
			last                sql.NullInt64
			row                 selfservicestore.RevisionRow
		)

		scanErr := rows.Scan(
			&ns, &blueprint, &name, &last,
			&row.RequestID,
			&row.Number,
			&row.Origin,
			&row.State,
			&row.Operation,
			&row.BlueprintVersion,
			&row.GitCommit,
			&row.JobID,
			&row.JobVersion,
			&row.SubmittedBy,
			&row.Agent,
			&row.Reason,
			&row.ReservationID,
			&row.DeadlineAtMs,
			&row.DocumentJSON,
			&row.RecordJSON,
			&row.CreatedAtMs,
			&row.UpdatedAtMs,
		)
		if scanErr != nil {
			return fmt.Errorf("read staged self-service revisions: %w", backup.ErrExportRead)
		}

		if !ns.Valid || !blueprint.Valid || !name.Valid || !last.Valid {
			return fmt.Errorf("staged revision %d of request %q has no request: %w",
				row.Number, row.RequestID, backup.ErrCorrupt)
		}

		row.Namespace, row.Blueprint, row.Name = ns.String, blueprint.String, name.String

		if checkErr := checkStagedSelfServiceRevision(&row, last.Int64); checkErr != nil {
			return checkErr
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged self-service revisions: %w", backup.ErrExportRead)
	}

	return nil
}

// checkStagedSelfServiceRevision checks one staged revision of a request whose last
// revision is last.
func checkStagedSelfServiceRevision(row *selfservicestore.RevisionRow, last int64) error {
	if _, err := selfservicestore.Revision(row); err != nil {
		return fmt.Errorf("staged self-service revision is not valid: %w: %w", err, backup.ErrCorrupt)
	}

	if row.Number > last {
		return fmt.Errorf("staged revision %d of request %q is after its last revision: %w",
			row.Number, row.RequestID, backup.ErrCorrupt)
	}

	return nil
}
