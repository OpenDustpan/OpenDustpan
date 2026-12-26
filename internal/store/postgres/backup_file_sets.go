package postgres

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/blobrefs"
	"opendustpan.org/opendustpan/internal/store/filesetstore"
	"opendustpan.org/opendustpan/pkg/backup"
)

// addFileSetBlobRefs adds the sealed tar file of each file set.
func addFileSetBlobRefs(ctx context.Context, q pgQuerier, table func(string) string, c *blobrefs.Collector) error {
	rows, err := statementOf(`SELECT f.namespace_id, f.tool, f.unit_id, f.item, f.tar_blob, f.stored_size, f.stored_md5,
	f.redacted_at_ms > 0, COALESCE(k.shredded_at_ms, 0) > 0 FROM `+table("file_sets")+` AS f LEFT JOIN `+table("item_keys")+` AS k ON k.namespace_id = f.namespace_id AND k.scope_id = f.unit_id AND k.kind = 'file-set'
	AND k.item = f.item ORDER BY f.namespace_id, f.tool, f.unit_id, f.item`).query(ctx, q)
	if err != nil {
		return fmt.Errorf("read backup file set blob references: %w", err)
	}

	defer rows.Close()

	for rows.Next() {
		var row blobrefs.FileSetRow

		scanErr := rows.Scan(&row.NamespaceID, &row.Tool, &row.UnitID, &row.Item, &row.Attempt, &row.StoredSize,
			&row.StoredMD5, &row.Redacted, &row.Shredded)
		if scanErr != nil {
			return fmt.Errorf("read backup file set blob references: %w", scanErr)
		}

		if addErr := c.FileSet(row); addErr != nil {
			return addErr
		}
	}

	if iterErr := rows.Err(); iterErr != nil {
		return fmt.Errorf("read backup file set blob references: %w", iterErr)
	}

	return nil
}

// checkStagedFileSets checks each file set of a staged backup with the rules of
// a stored row. It returns backup.ErrCorrupt for a row that fails.
//
// Defense in depth: the store checks a row again when it reads it. This check
// stays so that a bad row fails the restore and does not wait for a reader.
func checkStagedFileSets(ctx context.Context, pool pgQuerier, staging string) error {
	if err := checkStagingIdent(staging); err != nil {
		return err
	}

	rows, err := statementOf(
		`SELECT n.name, f.tool, f.unit_id, f.item, f.manifest, f.tar_sha256, f.tar_size, f.item_key_id,
	f.created_by, f.created_at_ms, f.tar_blob, f.stored_size, f.stored_md5, f.redacted_at_ms FROM `+stagingTable(staging, "file_sets")+` AS f LEFT JOIN `+
			stagingTable(staging, "namespaces")+` AS n ON n.id = f.namespace_id`,
	).query(ctx, pool)
	if err != nil {
		return fmt.Errorf("read staged file sets: %w", backup.ErrExportRead)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			row filesetstore.Row
			ns  *string
		)

		scanErr := rows.Scan(&ns, &row.Tool, &row.UnitID, &row.Item, &row.Manifest, &row.TarSha256, &row.TarSize,
			&row.ItemKeyID, &row.CreatedBy, &row.CreatedAtMs, &row.TarBlob, &row.StoredSize, &row.StoredMd5,
			&row.RedactedAtMs)
		if scanErr != nil {
			return fmt.Errorf("read staged file sets: %w", backup.ErrExportRead)
		}

		if ns == nil {
			return fmt.Errorf("staged file set %q has no namespace: %w", row.Item, backup.ErrCorrupt)
		}

		row.Namespace = *ns

		if _, rowErr := filesetstore.Decode(&row); rowErr != nil {
			return fmt.Errorf("staged file set %q is not valid: %w: %w", row.Item, rowErr, backup.ErrCorrupt)
		}
	}

	if rows.Err() != nil {
		return fmt.Errorf("read staged file sets: %w", backup.ErrExportRead)
	}

	return nil
}
