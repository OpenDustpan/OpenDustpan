package postgres

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/changeorderstore"
	"opendustpan.org/opendustpan/pkg/backup"
)

// pgCopyChangeOrderTables holds the COPY columns of the change order tables,
// in the order of backup.Tables.
func pgCopyChangeOrderTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "change_orders",
			columns: []string{
				"id", pgColNamespaceID, "title", pgColDescription, "creator_id", "creator_subject", "creator_kind",
				pgColState, pgColVersion, pgColRevision, "closed_by_id", "closed_by_subject", "closed_by_kind",
				"close_reason", "closed_at_ms", pgColCreatedAtMs, pgColUpdatedAtMs,
			},
			orderBy: []string{"id"},
		},
		{
			table: "change_order_units",
			columns: []string{
				"change_order_id", pgColRevision, pgColUnitID, pgColTool, pgColName, "position",
			},
			orderBy: []string{"change_order_id", pgColRevision, pgColUnitID},
		},
	}
}

// checkStagedDriftAndChangeOrders checks the staged drift results and the
// staged change orders, the tables of the namespace that hold rows of units.
func checkStagedDriftAndChangeOrders(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagedDriftResults(ctx, pool, staging); err != nil {
		return err
	}

	return checkStagedChangeOrders(ctx, pool, staging)
}

// checkStagedChangeOrders checks each change order row of a staged backup
// with the checks of a stored change order. A row that fails makes the
// backup corrupt. It returns backup.ErrCorrupt.
//
// Defense in depth: the store checks a row again when it reads it. This check
// stays so that a bad row fails the restore and does not wait for a reader.
func checkStagedChangeOrders(ctx context.Context, pool pgQuerier, staging string) error {
	units, err := stagedChangeOrderUnits(ctx, pool, staging)
	if err != nil {
		return err
	}

	query := `SELECT o.id, n.name, o.title, o.description, o.creator_id, o.creator_subject, o.creator_kind, o.state,
o.version, o.revision, o.closed_by_id, o.closed_by_subject, o.closed_by_kind, o.close_reason, o.closed_at_ms,
o.created_at_ms, o.updated_at_ms FROM ` + stagingTable(staging, "change_orders") + ` AS o LEFT JOIN ` +
		stagingTable(staging, "namespaces") + ` AS n ON n.id = o.namespace_id`

	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged change orders: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	var all []changeorderstore.StagedRow

	for rows.Next() {
		var (
			r  changeorderstore.Row
			ns *string
		)

		scanErr := rows.Scan(&r.ID, &ns, &r.Title, &r.Description, &r.CreatorID, &r.CreatorSubject, &r.CreatorKind,
			&r.State, &r.Version, &r.Revision, &r.ClosedByID, &r.ClosedBySubject, &r.ClosedByKind, &r.CloseReason,
			&r.ClosedAtMs, &r.CreatedAtMs, &r.UpdatedAtMs)
		if scanErr != nil {
			return fmt.Errorf("read staged change orders: %w", backup.ErrExportRead)
		}

		if ns != nil {
			r.NamespaceName = *ns
		}

		all = append(all, changeorderstore.StagedRow{Row: r, HasNamespace: ns != nil})
	}

	if err := rows.Err(); err != nil {
		return fmt.Errorf("read staged change orders: %w", backup.ErrExportRead)
	}

	if err := changeorderstore.CheckStaged(all, units); err != nil {
		return fmt.Errorf("%w: %w", err, backup.ErrCorrupt)
	}

	return nil
}

// stagedChangeOrderUnits reads the units of each staged change order.
func stagedChangeOrderUnits(
	ctx context.Context, pool pgQuerier, staging string,
) (map[changeorderstore.UnitKey][]changeorderstore.UnitRow, error) {
	query := `SELECT change_order_id, revision, unit_id, tool, name FROM ` +
		stagingTable(staging, "change_order_units") + ` ORDER BY change_order_id, revision, position`

	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return nil, fmt.Errorf("read staged change order units: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	out := map[changeorderstore.UnitKey][]changeorderstore.UnitRow{}

	for rows.Next() {
		var (
			k changeorderstore.UnitKey
			u changeorderstore.UnitRow
		)

		if err := rows.Scan(&k.ID, &k.Revision, &u.UnitID, &u.Tool, &u.Name); err != nil {
			return nil, fmt.Errorf("read staged change order units: %w", backup.ErrExportRead)
		}

		out[k] = append(out[k], u)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read staged change order units: %w", backup.ErrExportRead)
	}

	return out, nil
}
