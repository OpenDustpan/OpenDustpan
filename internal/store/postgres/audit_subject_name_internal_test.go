package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TestAuditSubjectNameFailsClosed makes the read of the name fail. The append
// must get an error: an entry with no name would say that the subject has no
// row.
func TestAuditSubjectNameFailsClosed(t *testing.T) {
	t.Parallel()

	f := principalNamespaceFixture{st: agentChecksIsolated(t)}
	f.mustExec(t, "ALTER TABLE principals RENAME COLUMN name TO moved_name")

	var e audit.Entry

	e.Subject = principal.NamespaceSubjectPrefix + "prn-1"

	if got, err := nameAuditSubject(t.Context(), f.queries(), e); err == nil {
		t.Errorf("entry with an unreadable name = %+v, want an error", got)
	}

	e.Subject = "corp:alice"

	if _, err := nameAuditSubject(t.Context(), f.queries(), e); err != nil {
		t.Errorf("entry of a person: %v, want no read of the name", err)
	}
}
