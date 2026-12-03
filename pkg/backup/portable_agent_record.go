package backup

// portableAgentRecordTables is the portable description of the agent record
// and its sponsors, in the order of Tables: the record before its sponsors,
// because each sponsor names one record.
func portableAgentRecordTables() []PortableTable {
	return []PortableTable{
		{
			Table:   TableAgentRecord,
			OrderBy: []string{portColPrincipalID},
			Columns: []Column{
				{Name: portColPrincipalID, Kind: KindText},
				{Name: "fallback_group_id", Kind: KindText},
				{Name: "creator_id", Kind: KindText},
				{Name: portColCreatedAtMs, Kind: KindTime},
			},
		},
		{
			Table:   TableAgentSponsor,
			OrderBy: []string{portColPrincipalID, "sponsor_id"},
			Columns: []Column{
				{Name: portColPrincipalID, Kind: KindText},
				{Name: "sponsor_id", Kind: KindText},
				{Name: "added_by", Kind: KindText},
				{Name: portColAddedAtMs, Kind: KindTime},
			},
		},
	}
}
