package postgres

// pgColItemID is a column name that more than one table of this file holds.
const pgColItemID = "item_id"

// pgColLastError is the column of the last error of a tombstone target.
const pgColLastError = "last_error"

// pgCopyRedactionTables holds the COPY columns of the redaction log tables, in
// the order of backup.Tables.
func pgCopyRedactionTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "redactions",
			columns: []string{
				"id", pgColNamespaceID, pgColTool, pgColUnitID, pgColKind, pgColItemID, pgColCause, pgColReason,
				"actor_subject", "actor_token_id", "actor_job_id", "item_key_id", "audit_hash", "blob_keys",
				"key_blobs", "redacted_at_ms",
			},
			orderBy: []string{"id"},
		},
		{
			table: "redaction_targets",
			columns: []string{
				"redaction_id", "ordinal", pgColKind, "ref", pgColState, "done_at_ms", "attempts", "last_try_at_ms",
				"next_try_at_ms", pgColReason, pgColFailures, "erased_count", "try_id",
			},
			orderBy: []string{"redaction_id", pgColOrdinal},
		},
		{
			table: "tombstones",
			columns: []string{
				"id",
				pgColNamespaceID,
				"namespace_name",
				pgColOwnerKind,
				pgColTool,
				pgColUnitID,
				"actor_subject",
				"actor_token_id",
				"actor_job_id",
				"audit_hash",
				"item_key_ids",
				"prefixes",
				pgColPurgedAtMs,
			},
			orderBy: []string{"id"},
		},
		{
			table: "tombstone_targets",
			columns: []string{
				"tombstone_id",
				pgColOrdinal,
				pgColKind,
				"ref",
				pgColState,
				pgColDoneAtMs,
				pgColAttempts,
				"last_try_at_ms",
				pgColLastError,
			},
			orderBy: []string{"tombstone_id", pgColOrdinal},
		},
	}
}
