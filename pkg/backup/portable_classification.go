package backup

// portableClassificationTables is the portable description of the service
// classification rules.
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
				{Name: "owner_id", Kind: KindText},
				{Name: portColCreatedBy, Kind: KindText},
				{Name: portColCreatedAtMs, Kind: KindTime},
				{Name: portColUpdatedAtMs, Kind: KindTime},
				{Name: "revision", Kind: KindInteger},
			},
		},
	}
}
