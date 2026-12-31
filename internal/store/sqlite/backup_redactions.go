package sqlite

// backupColItemID is a column name that more than one table of this file holds.
const backupColItemID = "item_id"

// sqliteRedactionBackupTables holds the backup columns of the redaction log
// tables, in the order of backup.Tables.
func sqliteRedactionBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: "redactions",
			columns: []string{
				"id",
				backupColNamespaceID,
				backupColTool,
				backupColUnitID,
				backupColKind,
				backupColItemID,
				backupColCause,
				backupColReason,
				"actor_subject",
				"actor_token_id",
				"actor_job_id",
				"item_key_id",
				"audit_hash",
				"blob_keys",
				"key_blobs",
				"redacted_at_ms",
			},
		},
		{
			table: "redaction_targets",
			columns: []string{
				"redaction_id", "ordinal", backupColKind, "ref", backupColState, "done_at_ms", "attempts",
				"last_try_at_ms", "next_try_at_ms", backupColReason, backupColFailures, "erased_count",
				"try_id",
			},
		},
	}
}
