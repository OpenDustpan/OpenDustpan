package backup

// Column names that the job tables share with other tables.
const (
	portColCause = "cause"
	portColPhase = "phase"
)

// portTableJobs is the name of the table of jobs.
const portTableJobs = "jobs"

// portableJobTables is the portable description of the tables of jobs and
// change freezes, in the order of Tables.
func portableJobTables() []PortableTable {
	return []PortableTable{
		{
			Table:   portTableJobs,
			OrderBy: []string{portColSeq},
			Columns: []Column{
				{Name: "id", Kind: KindText},
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColUnitID, Kind: KindText},
				{Name: portColSeq, Kind: KindInteger},
				{Name: portColState, Kind: KindText},
				{Name: "wait", Kind: KindText},
				{Name: "current_phase", Kind: KindInteger},
				{Name: "current_changes", Kind: KindBool},
				{Name: "current_operation", Kind: KindText},
				{Name: "idempotency_key", Kind: KindText},
				{Name: portColVersion, Kind: KindInteger},
				{Name: portColBody, Kind: KindText},
				{Name: portColCreatedAtMs, Kind: KindTime},
				{Name: portColUpdatedAtMs, Kind: KindTime},
				{Name: "state_changed_at_ms", Kind: KindTime},
			},
		},
		{
			Table:   "job_freezes",
			OrderBy: []string{"id"},
			Columns: []Column{
				{Name: "id", Kind: KindText},
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColReason, Kind: KindText},
				{Name: "starts_at_ms", Kind: KindTime},
				{Name: "ends_at_ms", Kind: KindTime},
				{Name: portColCreatedBy, Kind: KindText},
				{Name: "ended_by", Kind: KindText},
			},
		},
	}
}

// portableJobArtifactTables is the portable description of the tables of plans, log
// versions and log chunks, in the order of Tables.
func portableJobArtifactTables() []PortableTable {
	return []PortableTable{
		{
			Table:   "job_plans",
			OrderBy: []string{"id"},
			Columns: []Column{
				{Name: "id", Kind: KindText},
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColJobID, Kind: KindText},
				{Name: portColBody, Kind: KindText},
				{Name: portColCreatedAtMs, Kind: KindTime},
				{Name: portColExpiresAtMs, Kind: KindTime},
			},
		},
		{
			Table:   "job_logs",
			OrderBy: []string{"id"},
			Columns: []Column{
				{Name: "id", Kind: KindText},
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColJobID, Kind: KindText},
				{Name: portColPhase, Kind: KindInteger},
				{Name: "step", Kind: KindText},
				{Name: "token", Kind: KindInteger},
				{Name: portColCreatedAtMs, Kind: KindTime},
				{Name: portColExpiresAtMs, Kind: KindTime},
			},
		},
		{
			Table:   "job_log_chunks",
			OrderBy: []string{"log_id", portColSeq},
			Columns: []Column{
				{Name: "log_id", Kind: KindText},
				{Name: portColSeq, Kind: KindInteger},
				{Name: portColNamespaceID, Kind: KindText},
				{Name: portColSHA256Text, Kind: KindText},
				{Name: "size", Kind: KindInteger},
				{Name: "confirmed", Kind: KindInteger},
				{Name: "stored_size", Kind: KindInteger},
				{Name: "stored_md5", Kind: KindBytes},
				{Name: portColBlobKey, Kind: KindText},
			},
		},
		portableChangeHoldTable(),
	}
}

// portableChangeHoldTable describes the change holds. A restore merges them with
// the holds of the installation, so a hold that a person released stays
// released.
func portableChangeHoldTable() PortableTable {
	return PortableTable{
		Table:   "change_holds",
		OrderBy: []string{portColUnitID, portColCause, portColJobID, portColPhase},
		Columns: []Column{
			{Name: portColUnitID, Kind: KindText},
			{Name: portColCause, Kind: KindText},
			{Name: portColJobID, Kind: KindText},
			{Name: portColPhase, Kind: KindInteger},
			{Name: portColNamespaceID, Kind: KindText},
			{Name: portColTool, Kind: KindText},
			{Name: "operation_id", Kind: KindText},
			{Name: "claim_token", Kind: KindInteger},
			{Name: portColStartedAtMs, Kind: KindTime},
			{Name: "opened_at_ms", Kind: KindTime},
			{Name: "open_code", Kind: KindText},
			{Name: portColEndedAtMs, Kind: KindTime},
			{Name: "end_kind", Kind: KindText},
			{Name: "ended_by", Kind: KindText},
			{Name: "end_reason", Kind: KindText},
			{Name: "state_stored", Kind: KindBool},
			{Name: "accepted_outcome", Kind: KindText},
		},
	}
}
