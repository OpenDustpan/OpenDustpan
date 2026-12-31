package backup

// portColNumber is the column that holds the number of a version.
const portColNumber = "number"

// portColExprVersion is the column that holds the Expr version of a blueprint
// version.
const portColExprVersion = "expr_version"

// portableSelfServiceTables is the portable description of the tables of self-service
// blueprints, in the order of Tables: the blueprints with their drafts, then
// the published versions. The flag retired is an integer, 0 or 1, in both
// dialects, so a restore checks the value itself.
func portableSelfServiceTables() []PortableTable {
	return []PortableTable{
		{
			Table:   "self_service_blueprints",
			OrderBy: []string{portColNamespaceID, portColName},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColName, Kind: KindText},
				{Name: "draft_version", Kind: KindInteger},
				{Name: "draft_json", Kind: KindText},
				{Name: "draft_updated_at_ms", Kind: KindTime},
			},
		},
		{
			Table:   "self_service_blueprint_versions",
			OrderBy: []string{portColNamespaceID, portColName, portColNumber},
			Columns: []Column{
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColName, Kind: KindText},
				{Name: portColNumber, Kind: KindInteger},
				{Name: "draft_version", Kind: KindInteger},
				{Name: "document_json", Kind: KindText},
				{Name: portColExprVersion, Kind: KindText},
				{Name: "published_by", Kind: KindText},
				{Name: "published_at_ms", Kind: KindTime},
				{Name: "retired", Kind: KindInteger},
			},
		},
	}
}

// portableSelfServiceRequestTables is the portable description of the tables of
// self-service requests, in the order of Tables: the requests, then their
// revisions.
func portableSelfServiceRequestTables() []PortableTable {
	return []PortableTable{
		{
			Table:   "self_service_requests",
			OrderBy: []string{portColTOTPID},
			Columns: []Column{
				{Name: portColTOTPID, Kind: KindText},
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColBlueprint, Kind: KindText},
				{Name: portColName, Kind: KindText},
				{Name: "home_json", Kind: KindText},
				{Name: "ensure", Kind: KindText},
				{Name: "unit_name", Kind: KindText},
				{Name: portColUnitTool, Kind: KindText},
				{Name: portColUnitID, Kind: KindText},
				{Name: "unit_revision", Kind: KindInteger},
				{Name: "quota_scopes_json", Kind: KindText},
				{Name: "last_revision", Kind: KindInteger},
				{Name: "applied_revision", Kind: KindInteger},
				{Name: portColVersion, Kind: KindInteger},
				{Name: portColCreatedAtMs, Kind: KindTime},
				{Name: portColUpdatedAtMs, Kind: KindTime},
			},
		},
		{
			Table:   "self_service_revisions",
			OrderBy: []string{portColRequestID, portColNumber},
			Columns: []Column{
				{Name: portColRequestID, Kind: KindText},
				{Name: portColNumber, Kind: KindInteger},
				{Name: "origin", Kind: KindText},
				{Name: portColState, Kind: KindText},
				{Name: "operation", Kind: KindText},
				{Name: "blueprint_version", Kind: KindInteger},
				{Name: "git_commit", Kind: KindText},
				{Name: portColJobID, Kind: KindText},
				{Name: "job_version", Kind: KindInteger},
				{Name: "submitted_by", Kind: KindText},
				{Name: "agent", Kind: KindText},
				{Name: portColReason, Kind: KindText},
				{Name: portColReservationID, Kind: KindText},
				{Name: "key_id", Kind: KindText},
				{Name: "deadline_at_ms", Kind: KindTime},
				{Name: "document_json", Kind: KindText},
				{Name: "record_json", Kind: KindText},
				{Name: portColCreatedAtMs, Kind: KindTime},
				{Name: portColUpdatedAtMs, Kind: KindTime},
			},
		},
	}
}
