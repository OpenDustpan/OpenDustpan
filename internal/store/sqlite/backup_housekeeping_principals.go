package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Defense in depth: a backup can bypass principal creation. Check each reserved
// ID and each built-in row before the restore can use the grants of that ID.
// The query selects each row with a reserved ID and each built-in row. It does
// not select a row with a "housekeeping:" subject, a non-reserved ID and a
// non-built-in source. That row is safe: grants name the stable principal ID,
// never the subject, so the row holds no grant of a housekeeping principal.
func checkStagedHousekeepingPrincipals(ctx context.Context, conn *sql.DB) (err error) {
	// Only NULL denotes the installation. A name lookup could hide a dangling ID.
	rows, queryErr := statementOf(`SELECT id, subject, kind, source, namespace_id IS NOT NULL,
       break_glass, deleted_at_ms IS NOT NULL
FROM principals
WHERE id GLOB 'prn-housekeeping-*' OR source = 'builtin'`).query(ctx, conn)
	if queryErr != nil {
		return fmt.Errorf("read staged housekeeping principals: %w", backup.ErrExportRead)
	}
	defer func() {
		if closeErr := rows.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close staged housekeeping principals: %w", backup.ErrExportRead)
		}
	}()

	return checkHousekeepingRows(rows)
}

func checkHousekeepingRows(rows *sql.Rows) error {
	purposes := principal.HousekeepingPurposes()
	required := make(map[string]bool, len(purposes))
	for _, purpose := range purposes {
		required[purpose.ID()] = true
	}

	for rows.Next() {
		var p principal.Principal
		var scoped, deleted bool
		scanErr := rows.Scan(&p.ID, &p.Subject, &p.Kind, &p.Source, &scoped, &p.BreakGlass, &deleted)
		if scanErr != nil {
			return fmt.Errorf("read staged housekeeping principal: %w", backup.ErrExportRead)
		}

		// Only a known ID can appear in the error of the restore.
		if !required[p.ID] {
			return fmt.Errorf("unexpected staged housekeeping principal: %w", backup.ErrCorrupt)
		}
		if scoped || deleted || !principal.IsBuiltinHousekeeping(p) {
			return fmt.Errorf("invalid staged housekeeping principal %s: %w", p.ID, backup.ErrCorrupt)
		}
		delete(required, p.ID)
	}
	if rows.Err() != nil {
		return fmt.Errorf("read staged housekeeping principals: %w", backup.ErrExportRead)
	}

	for _, purpose := range purposes {
		if required[purpose.ID()] {
			return fmt.Errorf("missing staged housekeeping principal %s: %w", purpose.ID(), backup.ErrCorrupt)
		}
	}
	return nil
}

// Defense in depth: a retry can use a file that changed after the stage.
func checkSwapHousekeeping(ctx context.Context, path string) (err error) {
	conn, err := openStagedAccess(ctx, path)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close staged database: %w", backup.ErrExportRead)
		}
	}()
	return checkStagedHousekeepingPrincipals(ctx, conn)
}
