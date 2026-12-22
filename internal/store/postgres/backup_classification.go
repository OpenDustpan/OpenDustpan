package postgres

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/classificationstore"
	"opendustpan.org/opendustpan/pkg/backup"
)

// pgCopyClassificationTables holds the backup columns of the service
// classification rules and of the external principals.
func pgCopyClassificationTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: backup.TableServiceClassificationRules,
			columns: []string{
				"id", "namespace_id", pgColKind, "matcher", "existing_principals", pgColOwnerID, pgColCreatedBy,
				pgColCreatedAtMs, pgColUpdatedAtMs, pgColRevision,
			},
			orderBy: []string{"id"},
		},
		{
			table: backup.TableExternalPrincipals,
			columns: []string{
				pgColPrincipalID, "external_source", "external_id", "external_username", "classification_rule_id",
				"classified_at_ms", "classified_by", pgColOwnerID,
			},
			orderBy: []string{pgColPrincipalID},
		},
	}
}

// checkStagedClassifications checks each classification rule and each
// principal of an external account of a staged backup with the checks of a
// stored row. It returns backup.ErrCorrupt for a row that fails.
func checkStagedClassifications(ctx context.Context, pool pgQuerier, staging string) error {
	rules := fmt.Sprintf(classificationstore.StagedRuleQuery,
		stagingTable(staging, backup.TableServiceClassificationRules), stagingTable(staging, "namespaces"))
	if err := checkStagedClassificationRows(ctx, pool, rules, classificationstore.CheckStagedRule); err != nil {
		return err
	}

	principals := fmt.Sprintf(classificationstore.StagedPrincipalQuery,
		stagingTable(staging, backup.TableExternalPrincipals), stagingTable(staging, backup.TablePrincipals))

	return checkStagedClassificationRows(ctx, pool, principals, classificationstore.CheckStagedPrincipal)
}

// checkStagedClassificationRows runs check on each row of query.
func checkStagedClassificationRows(
	ctx context.Context, pool pgQuerier, query string, check func(scan classificationstore.Scan) error,
) error {
	rows, err := statementOf(query).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged classifications: %w", backup.ErrExportRead)
	}

	defer rows.Close()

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
