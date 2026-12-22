package postgres

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/selfservice"
	"opendustpan.org/opendustpan/internal/store/selfservicestore"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// pgColNumber is the column that holds the number of a version.
const pgColNumber = "number"

// pgCopySelfServiceTables holds the COPY columns of the tables of self-service
// blueprints and requests, in the order of backup.Tables.
func pgCopySelfServiceTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table:   "self_service_blueprints",
			columns: []string{pgColNamespaceID, pgColName, "draft_version", "draft_json", "draft_updated_at_ms"},
			orderBy: []string{pgColNamespaceID, pgColName},
		},
		{
			table: "self_service_blueprint_versions",
			columns: []string{
				pgColNamespaceID,
				pgColName,
				pgColNumber,
				"draft_version",
				"document_json",
				"expr_version",
				"published_by",
				"published_at_ms",
				"retired",
			},
			orderBy: []string{pgColNamespaceID, pgColName, pgColNumber},
		},
		{
			table: "self_service_requests",
			columns: []string{
				"id",
				pgColNamespaceID,
				pgColBlueprint,
				pgColName,
				"home_json",
				"ensure",
				"unit_name",
				pgColUnitTool,
				pgColUnitID,
				"quota_scopes_json",
				"last_revision",
				"applied_revision",
				pgColVersion,
				pgColCreatedAtMs,
				pgColUpdatedAtMs,
			},
			orderBy: []string{"id"},
		},
		{
			table: "self_service_revisions",
			columns: []string{
				pgColRequestID,
				pgColNumber,
				"origin",
				pgColState,
				"operation",
				"blueprint_version",
				"git_commit",
				pgColJobID,
				"job_version",
				"submitted_by",
				"agent",
				pgColReason,
				pgColReservationID,
				"deadline_at_ms",
				"document_json",
				"record_json",
				pgColCreatedAtMs,
				pgColUpdatedAtMs,
			},
			orderBy: []string{pgColRequestID, pgColNumber},
		},
	}
}

// checkStagedSelfService checks the rows of the staged self-service tables.
func checkStagedSelfService(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagedSelfServiceBlueprints(ctx, pool, staging); err != nil {
		return err
	}

	return checkStagedSelfServiceRequests(ctx, pool, staging)
}

// checkStagedSelfServiceBlueprints checks each draft and each published version of
// a staged backup with the rules of a stored blueprint. A row that fails makes
// the backup corrupt, so a restore never brings in a blueprint that the server
// would not serve. It returns backup.ErrCorrupt.
//
// Defense in depth: the store checks a row again when it reads it. This check
// stays so that a bad row fails the restore and does not wait for a reader.
func checkStagedSelfServiceBlueprints(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagedSelfServiceDrafts(ctx, pool, staging); err != nil {
		return err
	}

	return checkStagedSelfServiceVersions(ctx, pool, staging)
}

func checkStagedSelfServiceDrafts(ctx context.Context, pool pgQuerier, staging string) error {
	query := "SELECT n.name, b.name, b.draft_json FROM " + stagingTable(staging, "self_service_blueprints") +
		" AS b LEFT JOIN " + stagingTable(staging, "namespaces") + " AS n ON n.id = b.namespace_id"

	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged blueprints: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			ns   *string
			name string
			doc  string
		)

		if scanErr := rows.Scan(&ns, &name, &doc); scanErr != nil {
			return fmt.Errorf("read staged blueprints: %w", backup.ErrExportRead)
		}

		// A blueprint of a namespace that the backup does not hold is corrupt.
		// The LEFT JOIN keeps such a row in the result, and the NULL name fails it.
		if ns == nil {
			return fmt.Errorf("staged blueprint %q has no namespace: %w", name, backup.ErrCorrupt)
		}

		ref := selfservice.BlueprintRef{Namespace: namespace.Name(*ns), Name: name}
		if _, draftErr := selfservicestore.Draft(ref, doc); draftErr != nil {
			return fmt.Errorf("staged blueprint %q is not valid: %w: %w", name, draftErr, backup.ErrCorrupt)
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged blueprints: %w", backup.ErrExportRead)
	}

	return nil
}

func checkStagedSelfServiceVersions(ctx context.Context, pool pgQuerier, staging string) error {
	query := "SELECT n.name, v.name, v.number, v.draft_version, v.document_json, v.expr_version, v.published_by, " +
		"v.published_at_ms, v.retired FROM " + stagingTable(staging, "self_service_blueprint_versions") +
		" AS v LEFT JOIN " + stagingTable(staging, "namespaces") + " AS n ON n.id = v.namespace_id"

	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged blueprint versions: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			ns  *string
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

		if ns == nil {
			return fmt.Errorf("staged blueprint version %q has no namespace: %w", row.Name, backup.ErrCorrupt)
		}

		row.Namespace = *ns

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
func checkStagedSelfServiceRequests(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagedSelfServiceRequestRows(ctx, pool, staging); err != nil {
		return err
	}

	return checkStagedSelfServiceRevisions(ctx, pool, staging)
}

func checkStagedSelfServiceRequestRows(ctx context.Context, pool pgQuerier, staging string) error {
	query := "SELECT n.name, v.number, " +
		"r.id, r.blueprint, r.name, r.home_json, r.ensure, r.unit_name, r.unit_tool, r.unit_id, " +
		"r.quota_scopes_json, r.last_revision, r.applied_revision, r.version, r.created_at_ms, " +
		"r.updated_at_ms " +
		"FROM " + stagingTable(staging, "self_service_requests") + " AS r " +
		"LEFT JOIN " + stagingTable(staging, "namespaces") + " AS n ON n.id = r.namespace_id " +
		"LEFT JOIN " + stagingTable(staging, "self_service_revisions") + " AS v ON v.request_id = r.id AND v.number = r.last_revision"

	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged self-service requests: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			ns   *string
			last *int64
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
		if ns == nil || last == nil {
			return fmt.Errorf("staged self-service request %q has no namespace or no last revision: %w",
				row.ID, backup.ErrCorrupt)
		}

		row.Namespace = *ns

		if _, reqErr := selfservicestore.Request(&row); reqErr != nil {
			return fmt.Errorf("staged self-service request is not valid: %w: %w", reqErr, backup.ErrCorrupt)
		}
	}

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("read staged self-service requests: %w", backup.ErrExportRead)
	}

	return nil
}

func checkStagedSelfServiceRevisions(ctx context.Context, pool pgQuerier, staging string) error {
	query := "SELECT n.name, r.blueprint, r.name, r.last_revision, " +
		"v.request_id, v.number, v.origin, v.state, v.operation, v.blueprint_version, v.git_commit, " +
		"v.job_id, v.job_version, v.submitted_by, v.agent, v.reason, v.reservation_id, " +
		"v.deadline_at_ms, v.document_json, v.record_json, v.created_at_ms, v.updated_at_ms " +
		"FROM " + stagingTable(staging, "self_service_revisions") + " AS v " +
		"LEFT JOIN " + stagingTable(staging, "self_service_requests") + " AS r ON r.id = v.request_id " +
		"LEFT JOIN " + stagingTable(staging, "namespaces") + " AS n ON n.id = r.namespace_id"

	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged self-service revisions: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			ns, blueprint, name *string
			last                *int64
			row                 selfservicestore.RevisionRow
		)

		scanErr := rows.Scan(
			&ns,
			&blueprint,
			&name,
			&last,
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

		if ns == nil || blueprint == nil || name == nil || last == nil {
			return fmt.Errorf("staged revision %d of request %q has no request: %w",
				row.Number, row.RequestID, backup.ErrCorrupt)
		}

		row.Namespace, row.Blueprint, row.Name = *ns, *blueprint, *name

		if checkErr := checkStagedSelfServiceRevision(&row, *last); checkErr != nil {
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
