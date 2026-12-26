package postgres

// The column names that more than one table of this file holds.
const (
	pgColItemID    = "item_id"
	pgColLastError = "last_error"
)

// pgCopyRedactionTables holds the COPY columns of the redaction log tables, in
// the order of backup.Tables.
func pgCopyRedactionTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "redactions",
			columns: []string{
				"id", pgColNamespaceID, pgColTool, pgColUnitID, pgColKind, pgColItemID, pgColCause, pgColReason,
				"actor_subject", "actor_token_id", "actor_job_id", "item_key_id", "audit_hash", "blob_keys",
				"redacted_at_ms",
			},
			orderBy: []string{"id"},
		},
		{
			table: "redaction_targets",
			columns: []string{
				"redaction_id", "ordinal", pgColKind, "ref", pgColState, "done_at_ms", "attempts", "last_try_at_ms",
				pgColLastError,
			},
			orderBy: []string{"redaction_id", "ordinal"},
		},
	}
}
