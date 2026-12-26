package backup

// portColProfileID is the column that holds the ID of a profile.
const portColProfileID = "profile_id"

// portColTargetID is the column that holds the ID of the object that a row
// points to.
const portColTargetID = "target_id"

// portColLabelKey is the column that holds the key of a label.
const portColLabelKey = "label_key"

// portableProfileTables is the portable description of the profile tables
// (profiles, profile_revisions, profile_revision_units, profile_references and
// profile_tags), in the
// order of Tables.
func portableProfileTables() []PortableTable {
	return []PortableTable{
		{
			Table:   "profiles",
			OrderBy: []string{portColNamespaceID, "id"},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: "id", Kind: KindText},
				{Name: portColName, Kind: KindText},
				{Name: "latest", Kind: KindInteger},
				{Name: portColCreatedBy, Kind: KindText},
				{Name: portColCreatedAtMs, Kind: KindTime},
				{Name: portColUpdatedAtMs, Kind: KindTime},
				{Name: "deleted_at_ms", Kind: KindTime},
				{Name: "purge_after_ms", Kind: KindTime},
				{Name: "deletion_protection", Kind: KindBool},
			},
		},
		{
			Table:   "profile_revisions",
			OrderBy: []string{portColNamespaceID, portColProfileID, portColNumber},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColProfileID, Kind: KindText},
				{Name: portColNumber, Kind: KindInteger},
				{Name: "document", Kind: KindText},
				{Name: "document_sha256", Kind: KindText},
				{Name: "author", Kind: KindText},
				{Name: portColCreatedAtMs, Kind: KindTime},
				{Name: portColReason, Kind: KindText},
			},
		},
		{
			Table:   "profile_revision_units",
			OrderBy: []string{portColNamespaceID, portColProfileID, portColNumber, "block", "unit_key"},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColProfileID, Kind: KindText},
				{Name: portColNumber, Kind: KindInteger},
				{Name: "block", Kind: KindText},
				{Name: "unit_key", Kind: KindText},
				{Name: portColTool, Kind: KindText},
				{Name: portColUnitID, Kind: KindText},
				{Name: "unit_name", Kind: KindText},
			},
		},
		{
			Table:   "profile_references",
			OrderBy: []string{portColNamespaceID, portColProfileID, portColNumber, portColTargetID},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColProfileID, Kind: KindText},
				{Name: portColNumber, Kind: KindInteger},
				{Name: portColTargetID, Kind: KindText},
			},
		},
		{
			Table:   "profile_tags",
			OrderBy: []string{portColNamespaceID, portColProfileID, portColName},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColProfileID, Kind: KindText},
				{Name: portColName, Kind: KindText},
				{Name: portColNumber, Kind: KindInteger},
				{Name: "updated_by", Kind: KindText},
				{Name: portColUpdatedAtMs, Kind: KindTime},
			},
		},
	}
}

// portableProfileMetaTables is the portable description of the tables that
// describe profiles and their revisions and attach them (profile_labels,
// profile_retractions and profile_attachments), in the order of Tables.
func portableProfileMetaTables() []PortableTable {
	return []PortableTable{
		{
			Table:   "profile_labels",
			OrderBy: []string{portColNamespaceID, portColProfileID, portColLabelKey},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColProfileID, Kind: KindText},
				{Name: portColLabelKey, Kind: KindText},
				{Name: "label_value", Kind: KindText},
			},
		},
		{
			Table:   "profile_retractions",
			OrderBy: []string{portColNamespaceID, portColProfileID, portColNumber},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColProfileID, Kind: KindText},
				{Name: portColNumber, Kind: KindInteger},
				{Name: "replacement", Kind: KindInteger},
				{Name: portColReason, Kind: KindText},
				{Name: "retracted_by", Kind: KindText},
				{Name: "retracted_at_ms", Kind: KindTime},
			},
		},
		{
			Table:   "profile_attachments",
			OrderBy: []string{portColNamespaceID, "id"},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: "id", Kind: KindText},
				{Name: portColProfileID, Kind: KindText},
				{Name: "object_kind", Kind: KindText},
				{Name: portColObjectIDOfLock, Kind: KindText},
				{Name: "tag", Kind: KindText},
				{Name: "position", Kind: KindInteger},
				{Name: "authority_id", Kind: KindText},
				{Name: portColCreatedBy, Kind: KindText},
				{Name: portColCreatedAtMs, Kind: KindTime},
				{Name: portColVersion, Kind: KindInteger},
			},
		},
	}
}

// portableIssuerTables is the portable description of the tables of the
// issuer (issuer_keys and issuer_settings), in the order of Tables.
func portableIssuerTables() []PortableTable {
	return []PortableTable{
		{
			Table:   "issuer_keys",
			OrderBy: []string{portColNamespaceID, "id"},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: "id", Kind: KindText},
				{Name: "state", Kind: KindText},
				{Name: "public_key", Kind: KindBytes},
				{Name: "sealed", Kind: KindBytes},
				{Name: portColCreatedAtMs, Kind: KindTime},
				{Name: "activated_at_ms", Kind: KindTime},
				{Name: "retired_at_ms", Kind: KindTime},
				{Name: "deleted_at_ms", Kind: KindTime},
			},
		},
		{
			Table:   "issuer_settings",
			OrderBy: []string{portColNamespaceID},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: "issuer_url", Kind: KindText},
				{Name: "subject_template", Kind: KindText},
				{Name: "allow_block_subjects", Kind: KindBool},
				{Name: "include_actor_name", Kind: KindBool},
				{Name: portColVersion, Kind: KindInteger},
				{Name: portColUpdatedAtMs, Kind: KindTime},
				{Name: "updated_by", Kind: KindText},
				{Name: "copy_check", Kind: KindText},
			},
		},
	}
}
