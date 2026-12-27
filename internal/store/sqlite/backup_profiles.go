package sqlite

// backupColDocumentSha256 is the column that holds the hash of a document.
const backupColDocumentSha256 = "document_sha256"

// backupColBody is the column that holds a body.
const backupColBody = "body"

// backupColNumber is the column that holds the number of a revision or a
// version.
const backupColNumber = "number"

// backupColProfileID is the column that holds the ID of a profile.
const backupColProfileID = "profile_id"

// sqliteProfileBackupTables holds the backup columns of the profile tables,
// in the order of backup.Tables.
func sqliteProfileBackupTables() []sqliteBackupTable {
	return []sqliteBackupTable{
		{
			table: "profiles",
			columns: []string{
				backupColNamespaceID, "id", backupColName, "latest", backupColCreatedBy, backupColCreatedAtMs,
				backupColUpdatedAtMs, "deleted_at_ms", "purge_after_ms", "deletion_protection",
			},
		},
		{
			table: "profile_revisions",
			columns: []string{
				backupColNamespaceID,
				backupColProfileID,
				backupColNumber,
				"document",
				backupColDocumentSha256,
				"author",
				backupColCreatedAtMs,
				backupColReason,
			},
		},
		profileUnitsBackupTable(),
		{
			table:   "profile_references",
			columns: []string{backupColNamespaceID, backupColProfileID, backupColNumber, "target_id"},
		},
		{
			table: "profile_tags",
			columns: []string{
				backupColNamespaceID, backupColProfileID, backupColName, backupColNumber, backupColUpdatedBy,
				backupColUpdatedAtMs,
			},
		},
		{
			table:   "profile_labels",
			columns: []string{backupColNamespaceID, backupColProfileID, "label_key", "label_value"},
		},
		{
			table: "profile_retractions",
			columns: []string{
				backupColNamespaceID, backupColProfileID, backupColNumber, "replacement", backupColReason,
				"retracted_by", "retracted_at_ms",
			},
		},
		sqliteProfileAttachmentTable(),
		{
			table: "issuer_keys",
			columns: []string{
				backupColNamespaceID,
				"id",
				backupColState,
				backupColPublicKey,
				"sealed",
				backupColCreatedAtMs,
				"activated_at_ms",
				backupColRetiredAtMs,
				"deleted_at_ms",
			},
		},
		{
			table: "issuer_settings",
			columns: []string{
				backupColNamespaceID, "issuer_url", "subject_template", "allow_block_subjects", "include_actor_name",
				backupColVersion, backupColUpdatedAtMs, backupColUpdatedBy, "copy_check",
			},
		},
	}
}

// sqliteProfileAttachmentTable holds the backup columns of the profile attachments.
func sqliteProfileAttachmentTable() sqliteBackupTable {
	return sqliteBackupTable{
		table: "profile_attachments",
		columns: []string{
			backupColNamespaceID, "id", backupColProfileID, "object_kind", backupColObjectID, "tag", backupColPosition,
			"authority_id", backupColCreatedBy, backupColCreatedAtMs, backupColVersion,
		},
	}
}

// profileUnitsBackupTable holds the backup columns of the sources of the
// revisions.
func profileUnitsBackupTable() sqliteBackupTable {
	return sqliteBackupTable{
		table: "profile_revision_units",
		columns: []string{
			backupColNamespaceID, backupColProfileID, backupColNumber, "block", "unit_key", "tool", "unit_id",
			"unit_name",
		},
	}
}
