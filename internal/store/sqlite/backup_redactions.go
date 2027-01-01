package sqlite

// backupColItemID is a column name that more than one table of this file holds.
const backupColItemID = "item_id"

// backupColLastError is the column of the last error of a tombstone target.
const backupColLastError = "last_error"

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
		{
			table: "tombstones",
			columns: []string{
				"id",
				backupColNamespaceID,
				"namespace_name",
				backupColOwnerKind,
				backupColTool,
				backupColUnitID,
				"actor_subject",
				"actor_token_id",
				"actor_job_id",
				"audit_hash",
				"item_key_ids",
				"prefixes",
				backupColPurgedAtMs,
			},
		},
		{
			table: "tombstone_targets",
			columns: []string{
				"tombstone_id",
				backupColOrdinal,
				backupColKind,
				"ref",
				backupColState,
				backupColDoneAtMs,
				backupColAttempts,
				"last_try_at_ms",
				backupColLastError,
			},
		},
	}
}
