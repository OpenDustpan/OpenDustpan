package backup

// portableClassificationTables is the portable description of the service
// classification rules and of the external principals.
func portableClassificationTables() []PortableTable {
	return []PortableTable{
		{
			Table:   TableServiceClassificationRules,
			OrderBy: []string{"id"},
			Columns: []Column{
				{Name: "id", Kind: KindText},
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColKind, Kind: KindText},
				{Name: "matcher", Kind: KindText},
				{Name: "existing_principals", Kind: KindText},
				{Name: portColOwnerID, Kind: KindText},
				{Name: portColCreatedBy, Kind: KindText},
				{Name: portColCreatedAtMs, Kind: KindTime},
				{Name: portColUpdatedAtMs, Kind: KindTime},
				{Name: portColRevision, Kind: KindInteger},
			},
		},
		{
			Table:   TableExternalPrincipals,
			OrderBy: []string{portColPrincipalID},
			Columns: []Column{
				{Name: portColPrincipalID, Kind: KindText},
				{Name: "external_source", Kind: KindText},
				{Name: "external_id", Kind: KindText},
				{Name: "external_username", Kind: KindText},
				{Name: "classification_rule_id", Kind: KindText},
				{Name: "classified_at_ms", Kind: KindInteger},
				{Name: "classified_by", Kind: KindText},
				{Name: portColOwnerID, Kind: KindText},
			},
		},
	}
}
