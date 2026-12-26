package errcode

// The codes of the audit chain of the installation. A code is never removed
// and never changes its meaning.
const (
	// AuditChainChanged is a change of the state of the audit chain that another
	// change of the state came before.
	AuditChainChanged = "audit-chain.changed"
)

// auditChainSpecs are the codes of the audit chain of the installation.
func auditChainSpecs() []Spec {
	return []Spec{
		{Code: AuditChainChanged, Meaning: "another instance changed the state of the audit chain first", Args: nil},
	}
}
