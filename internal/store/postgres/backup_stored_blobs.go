package postgres

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/blobrefs"
	"opendustpan.org/opendustpan/internal/store/registrystore"
	"opendustpan.org/opendustpan/pkg/backup"
)

// addStoredBlobRefs adds the blob references of the rows of job plans, of job
// log chunks, of file sets and of registry releases to c. table maps a table name to the
// name that the query uses: the quoted name for the live tables, and the name
// in the staging schema for a staged backup. A row without the size and the
// MD5 of the stored bytes goes to the list of blobs that the backup does not
// copy.
func addStoredBlobRefs(ctx context.Context, q pgQuerier, table func(string) string, c *blobrefs.Collector) error {
	if err := addPlanBlobRefs(ctx, q, table, c); err != nil {
		return err
	}

	if err := addChunkBlobRefs(ctx, q, table, c); err != nil {
		return err
	}

	if err := addFileSetBlobRefs(ctx, q, table, c); err != nil {
		return err
	}
	if err := addUnstoredBlobRefs(ctx, q, table, c); err != nil {
		return err
	}

	return addReleaseBlobRefs(ctx, q, table, c)
}

// addUnstoredBlobRefs adds the kept recovery files of changing steps.
func addUnstoredBlobRefs(ctx context.Context, q pgQuerier, table func(string) string, c *blobrefs.Collector) error {
	rows, err := statementOf("SELECT namespace_id, job_id, blob_key, stored_size, stored_md5 FROM "+
		table(
			"job_unstored_states",
		)+" WHERE result = 'kept' ORDER BY namespace_id, job_id, attempt_id, invocation_id").query(ctx, q)
	if err != nil {
		return fmt.Errorf("read backup recovery file blob references: %w", err)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			row  blobrefs.UnstoredRow
			size *int64
		)
		if scanErr := rows.Scan(&row.NamespaceID, &row.JobID, &row.BlobKey, &size, &row.StoredMD5); scanErr != nil {
			return fmt.Errorf("read backup recovery file blob references: %w", scanErr)
		}
		if size != nil {
			row.StoredSize = *size
		}
		if addErr := c.Unstored(row); addErr != nil {
			return addErr
		}
	}

	if iterErr := rows.Err(); iterErr != nil {
		return fmt.Errorf("read backup recovery file blob references: %w", iterErr)
	}

	return nil
}

// addPlanBlobRefs adds the parts of each stored plan. The item key of a
// shredded plan has no blob.
func addPlanBlobRefs(ctx context.Context, q pgQuerier, table func(string) string, c *blobrefs.Collector) error {
	rows, err := statementOf("SELECT p.namespace_id, p.job_id, p.id, p.body, COALESCE(k.shredded_at_ms, 0) > 0 FROM "+
		table("job_plans")+" AS p LEFT JOIN "+table("item_keys")+
		" AS k ON k.namespace_id = p.namespace_id AND k.kind = 'plan' AND k.item = p.id ORDER BY p.id").query(ctx, q)
	if err != nil {
		return fmt.Errorf("read backup plan blob references: %w", err)
	}

	defer rows.Close()

	for rows.Next() {
		var row blobrefs.PlanRow

		if scanErr := rows.Scan(&row.NamespaceID, &row.JobID, &row.ID, &row.Body, &row.Shredded); scanErr != nil {
			return fmt.Errorf("read backup plan blob references: %w", scanErr)
		}

		if addErr := c.Plan(row); addErr != nil {
			return addErr
		}
	}

	if iterErr := rows.Err(); iterErr != nil {
		return fmt.Errorf("read backup plan blob references: %w", iterErr)
	}

	return nil
}

// addChunkBlobRefs adds each confirmed log chunk. The job of a chunk comes from
// its log version row. The item key of a shredded log version has no blob.
func addChunkBlobRefs(ctx context.Context, q pgQuerier, table func(string) string, c *blobrefs.Collector) error {
	rows, err := statementOf("SELECT c.namespace_id, l.job_id, c.log_id, c.seq, c.confirmed = 1, "+
		"COALESCE(k.shredded_at_ms, 0) > 0, c.stored_size, c.stored_md5, c.blob_key FROM "+table("job_log_chunks")+
		" AS c LEFT JOIN "+table("job_logs")+" AS l ON l.id = c.log_id AND l.namespace_id = c.namespace_id LEFT JOIN "+
		table("item_keys")+" AS k ON k.namespace_id = c.namespace_id AND k.kind = 'job-log' AND k.item = c.log_id "+
		"ORDER BY c.log_id, c.seq").query(ctx, q)
	if err != nil {
		return fmt.Errorf("read backup chunk blob references: %w", err)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			row   blobrefs.ChunkRow
			jobID *string
		)

		scanErr := rows.Scan(
			&row.NamespaceID, &jobID, &row.LogID, &row.Seq, &row.Confirmed, &row.Shredded, &row.StoredSize,
			&row.StoredMD5, &row.BlobKey,
		)
		if scanErr != nil {
			return fmt.Errorf("read backup chunk blob references: %w", scanErr)
		}

		if jobID == nil {
			return fmt.Errorf("log chunk %d of log %q has no log version: %w", row.Seq, row.LogID, backup.ErrCorrupt)
		}

		row.JobID = *jobID

		if addErr := c.Chunk(row); addErr != nil {
			return addErr
		}
	}

	if iterErr := rows.Err(); iterErr != nil {
		return fmt.Errorf("read backup chunk blob references: %w", iterErr)
	}

	return nil
}

// addReleaseBlobRefs adds the files of each registry release.
func addReleaseBlobRefs(ctx context.Context, q pgQuerier, table func(string) string, c *blobrefs.Collector) error {
	rows, err := statementOf("SELECT r.namespace_id, n.name, r.kind, r.name, r.system, r.version, r.sums_file, "+
		"r.sums_sha256, r.signature_file, r.signature_sha256, r.key_fingerprint, r.protocols, r.published_by, "+
		"r.archives_json, r.published_at_ms, r.stored_files_json, r.release_state FROM "+
		table("registry_releases")+" AS r JOIN "+
		table(
			"namespaces",
		)+" AS n ON n.id = r.namespace_id ORDER BY r.namespace_id, r.kind, r.name, r.system, r.version").query(ctx, q)
	if err != nil {
		return fmt.Errorf("read backup registry blob references: %w", err)
	}

	defer rows.Close()

	for rows.Next() {
		var (
			nsID string
			row  registrystore.Row
		)

		scanErr := rows.Scan(
			&nsID, &row.Namespace, &row.Kind, &row.Name, &row.System, &row.Version, &row.SumsFile, &row.SumsSHA256,
			&row.SignatureFile, &row.SignatureSHA256, &row.KeyFingerprint, &row.Protocols, &row.PublishedBy,
			&row.ArchivesJSON, &row.PublishedAtMs, &row.StoredFilesJSON, &row.State,
		)
		if scanErr != nil {
			return fmt.Errorf("read backup registry blob references: %w", scanErr)
		}

		rel, relErr := registrystore.Release(row)
		if relErr != nil {
			return fmt.Errorf("registry release %s/%s %s@%s (%s): %w: %w",
				row.Namespace, row.Kind, row.Name, row.Version, row.System, relErr, backup.ErrCorrupt)
		}

		if addErr := c.Release(blobrefs.ReleaseRow{NamespaceID: nsID, Release: rel}); addErr != nil {
			return addErr
		}
	}

	if iterErr := rows.Err(); iterErr != nil {
		return fmt.Errorf("read backup registry blob references: %w", iterErr)
	}

	return nil
}
