package errcode

// The codes of the audit log. A code is never removed and never changes its
// meaning.
const (
	// AuditChainChanged is a write of the state of the audit chain that another
	// change of the state came before.
	AuditChainChanged = "audit.chain-changed"
	// AuditEntryNotFound is a sequence at which the scope holds no audit
	// entry.
	AuditEntryNotFound = "audit.entry-not-found"
	// AuditEntryReadUnavailable is a read of one audit entry on a server whose
	// store cannot read one entry.
	AuditEntryReadUnavailable = "audit.entry-read-unavailable"
	// AuditExportNotRecorded is an export of the audit log that the server
	// refused because it could not write the audit entry of the export.
	AuditExportNotRecorded = "audit.export-not-recorded"
	// AuditObjectListUnavailable is a list of the audit entries of one object
	// on a server whose store cannot list them.
	AuditObjectListUnavailable = "audit.object-list-unavailable"
	// AuditReasonInvalid is a reason for an audited action that is empty, too
	// long or not plain text.
	AuditReasonInvalid = "audit.reason-invalid"
)

// auditSpecs are the codes of the audit log.
func auditSpecs() []Spec {
	return []Spec{
		{Code: AuditChainChanged, Meaning: "another instance changed the state of the audit chain first", Args: nil},
		{Code: AuditEntryNotFound, Meaning: "the scope holds no audit entry at the sequence", Args: nil},
		{
			Code:    AuditEntryReadUnavailable,
			Meaning: "the store of the server cannot read one audit entry",
			Args:    nil,
		},
		{
			Code:    AuditExportNotRecorded,
			Meaning: "the server could not write the audit entry of the export, so it sent no entries",
			Args:    nil,
		},
		{
			Code:    AuditObjectListUnavailable,
			Meaning: "the store of the server cannot list the audit entries of one object",
			Args:    nil,
		},
		{Code: AuditReasonInvalid, Meaning: "the reason of the audited action is not valid", Args: nil},
	}
}
