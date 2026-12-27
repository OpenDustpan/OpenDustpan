package postgres

// pgColDocumentSha256 is the column that holds the hash of a document.
const pgColDocumentSha256 = "document_sha256"

// pgColBody is the column that holds a body.
const pgColBody = "body"

// pgColProfileID is the column that holds the ID of a profile.
const pgColProfileID = "profile_id"

// pgColTargetID is the column that holds the ID of the object that a row
// points to.
const pgColTargetID = "target_id"

// pgColLabelKey is the column that holds the key of a label.
const pgColLabelKey = "label_key"

// pgCopyProfileTables holds the COPY columns of the profile tables and the issuer tables, in the
// order of backup.Tables.
func pgCopyProfileTables() []pgCopyTable {
	return []pgCopyTable{
		{
			table: "profiles",
			columns: []string{
				pgColNamespaceID, "id", pgColName, "latest", pgColCreatedBy, pgColCreatedAtMs, pgColUpdatedAtMs,
				"deleted_at_ms", "purge_after_ms", "deletion_protection",
			},
			orderBy: []string{pgColNamespaceID, "id"},
		},
		{
			table: "profile_revisions",
			columns: []string{
				pgColNamespaceID,
				pgColProfileID,
				pgColNumber,
				"document",
				pgColDocumentSha256,
				"author",
				pgColCreatedAtMs,
				pgColReason,
			},
			orderBy: []string{pgColNamespaceID, pgColProfileID, pgColNumber},
		},
		profileUnitsBackupTable(),
		{
			table:   "profile_references",
			columns: []string{pgColNamespaceID, pgColProfileID, pgColNumber, pgColTargetID},
			orderBy: []string{pgColNamespaceID, pgColProfileID, pgColNumber, pgColTargetID},
		},
		{
			table: "profile_tags",
			columns: []string{
				pgColNamespaceID, pgColProfileID, pgColName, pgColNumber, pgColUpdatedBy, pgColUpdatedAtMs,
			},
			orderBy: []string{pgColNamespaceID, pgColProfileID, pgColName},
		},
		{
			table:   "profile_labels",
			columns: []string{pgColNamespaceID, pgColProfileID, pgColLabelKey, "label_value"},
			orderBy: []string{pgColNamespaceID, pgColProfileID, pgColLabelKey},
		},
		{
			table: "profile_retractions",
			columns: []string{
				pgColNamespaceID, pgColProfileID, pgColNumber, "replacement", pgColReason, "retracted_by",
				"retracted_at_ms",
			},
			orderBy: []string{pgColNamespaceID, pgColProfileID, pgColNumber},
		},
		pgCopyProfileAttachmentTable(),
		{
			table: "issuer_keys",
			columns: []string{
				pgColNamespaceID, "id", pgColState, pgColPublicKey, "sealed", pgColCreatedAtMs, "activated_at_ms",
				pgColRetiredAtMs, "deleted_at_ms",
			},
			orderBy: []string{pgColNamespaceID, "id"},
		},
		{
			table: "issuer_settings",
			columns: []string{
				pgColNamespaceID, "issuer_url", "subject_template", "allow_block_subjects", "include_actor_name",
				pgColVersion, pgColUpdatedAtMs, pgColUpdatedBy, "copy_check",
			},
			orderBy: []string{pgColNamespaceID},
		},
	}
}

// pgCopyProfileAttachmentTable holds the backup columns of the profile attachments.
func pgCopyProfileAttachmentTable() pgCopyTable {
	return pgCopyTable{
		table: "profile_attachments",
		columns: []string{
			pgColNamespaceID, "id", pgColProfileID, "object_kind", pgColObjectID, "tag", pgColPosition, "authority_id",
			pgColCreatedBy, pgColCreatedAtMs, pgColVersion,
		},
		orderBy: []string{pgColNamespaceID, "id"},
	}
}

// profileUnitsBackupTable holds the backup columns of the sources of the
// revisions.
func profileUnitsBackupTable() pgCopyTable {
	return pgCopyTable{
		table: "profile_revision_units",
		columns: []string{
			pgColNamespaceID, pgColProfileID, pgColNumber, "block", "unit_key", "tool", "unit_id", "unit_name",
		},
		orderBy: []string{pgColNamespaceID, pgColProfileID, pgColNumber, "block", "unit_key"},
	}
}
