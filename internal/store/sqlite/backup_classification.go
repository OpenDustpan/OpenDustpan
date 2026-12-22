package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/classificationstore"
	"opendustpan.org/opendustpan/pkg/backup"
)

// sqliteClassificationBackupTables holds the backup columns of the service
// classification rules and of the external principals.
func sqliteClassificationBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: backup.TableServiceClassificationRules,
			columns: []string{
				"id",
				backupColNamespaceID,
				backupColKind,
				"matcher",
				"existing_principals",
				backupColOwnerID,
				backupColCreatedBy,
				backupColCreatedAtMs,
				backupColUpdatedAtMs,
				backupColRevision,
			},
		},
		{
			table: backup.TableExternalPrincipals,
			columns: []string{
				backupColPrincipalID, "external_source", "external_id", "external_username", "classification_rule_id",
				"classified_at_ms", "classified_by", backupColOwnerID,
			},
		},
	}
}

// checkStagedClassifications checks each classification rule and each
// principal of an external account of a staged backup with the checks of a
// stored row. It returns backup.ErrCorrupt for a row that fails.
func checkStagedClassifications(ctx context.Context, conn *sql.DB) error {
	rules := fmt.Sprintf(classificationstore.StagedRuleQuery, backup.TableServiceClassificationRules, "namespaces")
	if err := checkStagedClassificationRows(ctx, conn, rules, classificationstore.CheckStagedRule); err != nil {
		return err
	}

	principals := fmt.Sprintf(
		classificationstore.StagedPrincipalQuery,
		backup.TableExternalPrincipals,
		backup.TablePrincipals,
	)

	return checkStagedClassificationRows(ctx, conn, principals, classificationstore.CheckStagedPrincipal)
}

// checkStagedClassificationRows runs check on each row of query.
func checkStagedClassificationRows(
	ctx context.Context, conn *sql.DB, query string, check func(scan classificationstore.Scan) error,
) (err error) {
	rows, err := statementOf(query).query(ctx, conn)
	if err != nil {
		return fmt.Errorf("read staged classifications: %w", backup.ErrExportRead)
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("read staged classifications: %w", backup.ErrExportRead)
		}
	}()

	for rows.Next() {
		checkErr := check(rows.Scan)
		if errors.Is(checkErr, classificationstore.ErrCorrupt) {
			return fmt.Errorf("staged classifications: %w: %w", checkErr, backup.ErrCorrupt)
		}

		if checkErr != nil {
			return fmt.Errorf("read staged classifications: %w", backup.ErrExportRead)
		}
	}

	if rows.Err() != nil {
		return fmt.Errorf("read staged classifications: %w", backup.ErrExportRead)
	}

	return nil
}
