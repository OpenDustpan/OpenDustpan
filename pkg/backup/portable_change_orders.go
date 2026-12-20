package backup

// portableChangeOrderTables is the portable description of the change order
// tables, in the order of Tables.
func portableChangeOrderTables() []PortableTable {
	return []PortableTable{
		{
			Table:   "change_orders",
			OrderBy: []string{"id"},
			Columns: []Column{
				{Name: "id", Kind: KindText},
				{Name: portColNamespaceID, Kind: KindText},
				{Name: "title", Kind: KindText},
				{Name: portColDescription, Kind: KindText},
				{Name: "creator_id", Kind: KindText},
				{Name: "creator_subject", Kind: KindText},
				{Name: "creator_kind", Kind: KindText},
				{Name: portColState, Kind: KindText},
				{Name: portColVersion, Kind: KindInteger},
				{Name: portColRevision, Kind: KindInteger},
				{Name: "closed_by_id", Kind: KindText},
				{Name: "closed_by_subject", Kind: KindText},
				{Name: "closed_by_kind", Kind: KindText},
				{Name: "close_reason", Kind: KindText},
				{Name: "closed_at_ms", Kind: KindTime},
				{Name: portColCreatedAtMs, Kind: KindTime},
				{Name: portColUpdatedAtMs, Kind: KindTime},
			},
		},
		{
			Table:   "change_order_units",
			OrderBy: []string{"change_order_id", portColRevision, portColUnitID},
			Columns: []Column{
				{Name: "change_order_id", Kind: KindText},
				{Name: portColRevision, Kind: KindInteger},
				{Name: portColUnitID, Kind: KindText},
				{Name: portColTool, Kind: KindText},
				{Name: portColName, Kind: KindText},
				{Name: "position", Kind: KindInteger},
			},
		},
	}
}
