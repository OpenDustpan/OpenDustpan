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
				{Name: portColStep, Kind: KindText},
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
				{Name: portColStoredSize, Kind: KindInteger},
				{Name: portColStoredMD5, Kind: KindBytes},
				{Name: portColBlobKey, Kind: KindText},
			},
		},
		portableUnstoredStateTable(),
		portableChangeHoldTable(),
	}
}

// portableUnstoredStateTable describes the kept recovery files and losses of
// changing steps. A restore preserves the encrypted file and its receipt.
func portableUnstoredStateTable() PortableTable {
	return PortableTable{
		Table:   "job_unstored_states",
		OrderBy: []string{portColNamespaceID, "job_id", "attempt_id", "invocation_id"},
		Columns: []Column{
			{Name: portColNamespaceID, Kind: KindText},
			{Name: portColJobID, Kind: KindText},
			{Name: "attempt_id", Kind: KindText},
			{Name: "invocation_id", Kind: KindText},
			{Name: "workspace_id", Kind: KindText},
			{Name: "session_id", Kind: KindText},
			{Name: portColStep, Kind: KindText},
			{Name: "claim_id", Kind: KindText},
			{Name: "timing", Kind: KindText},
			{Name: "result", Kind: KindText},
			{Name: "reason", Kind: KindText},
			{Name: "item_key", Kind: KindText},
			{Name: "blob_key", Kind: KindText},
			{Name: portColStoredMD5, Kind: KindText},
			{Name: portColStoredSize, Kind: KindInteger},
			{Name: "sha256", Kind: KindText},
			{Name: "size", Kind: KindInteger},
			{Name: "received_at_ms", Kind: KindTime},
			{Name: "stored_at_ms", Kind: KindTime},
			{Name: "expires_at_ms", Kind: KindTime},
			{Name: "reconciled_at_ms", Kind: KindTime},
			{Name: "stored_version_id", Kind: KindText},
			{Name: "stored_by", Kind: KindText},
		},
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
			{Name: portColEndReason, Kind: KindText},
			{Name: "state_stored", Kind: KindBool},
			{Name: "state_refused", Kind: KindBool},
			{Name: "base_state_version_id", Kind: KindText},
			{Name: "accepted_outcome", Kind: KindText},
		},
	}
}
