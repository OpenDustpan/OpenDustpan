package sqlite

// The column names that more than one table of this file holds.
const (
	backupColItemID    = "item_id"
	backupColLastError = "last_error"
)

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
				"redacted_at_ms",
			},
		},
		{
			table: "redaction_targets",
			columns: []string{
				"redaction_id", "ordinal", backupColKind, "ref", backupColState, "done_at_ms", "attempts",
				"last_try_at_ms", backupColLastError,
			},
		},
	}
}
