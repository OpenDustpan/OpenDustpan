package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/classificationstore"
	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/installation"
)

// sqliteClassificationBackupTables holds the backup columns of the service
// classification rules and of the external principals.
func sqliteClassificationBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: backup.TableServiceClassificationRules,
			columns: []string{
				"id",
				"glob",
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
				backupColPrincipalID, "username", "classification_rule_id", "classified_at_ms", "classified_by",
				backupColOwnerID,
			},
		},
	}
}

// checkStagedClassifications checks each classification rule and each external
// principal of a staged backup with the checks of a stored row. live is the kind
// of the live installation. It returns backup.ErrCorrupt for a row that fails.
func checkStagedClassifications(ctx context.Context, conn *sql.DB, live installation.Kind) error {
	rules := fmt.Sprintf(classificationstore.StagedRuleQuery, backup.TableServiceClassificationRules)
	if err := checkStagedClassificationRows(ctx, conn, rules, classificationstore.CheckStagedRule); err != nil {
		return err
	}

	principals := fmt.Sprintf(
		classificationstore.StagedPrincipalQuery,
		backup.TableAccessTokens,
		backup.TableExternalPrincipals,
		backup.TablePrincipals,
	)

	check := classificationstore.PrincipalCheck{DevDataGoes: live == installation.KindProduction}

	return checkStagedClassificationRows(ctx, conn, principals, check.Row)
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
		if errors.Is(checkErr, classificationstore.ErrStagedRow) {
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
