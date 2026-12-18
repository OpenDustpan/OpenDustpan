package postgres

import (
	"strings"
	"testing"
)

// TestPrincipalNamespaceRefusesMissingNamespace sends a hostile namespace
// straight to the database, as a restored backup or a write that skipped the
// store would. The column principals.namespace holds NULL for the
// installation or the name of a namespace that exists. It fails when the
// foreign key is removed from the baseline. Defense in depth: the fence
// check of the service and the check of a kept principal in a restore refuse
// the same rows; this test does not rely on them.
func TestPrincipalNamespaceRefusesMissingNamespace(t *testing.T) {
	t.Parallel()

	st := agentChecksIsolated(t)
	ctx := t.Context()

	const insert = "INSERT INTO principals (id, subject, display_name, kind, source, created_at_ms, updated_at_ms, namespace)" +
		" VALUES ($1, $2, 'Check', 'service', 'local', 1000, 1000, $3)"

	// The empty string is not a namespace: only NULL means the installation.
	for _, value := range []string{"", "no-such-namespace", " ", "NO-SUCH"} {
		_, err := st.pool.Exec(ctx, insert, "prn-ns-bad", "ns-bad", value)
		if err == nil || !strings.Contains(err.Error(), "principals_namespace_fkey") {
			t.Errorf("insert with namespace %q: err = %v, want a refusal by the foreign key", value, err)
		}
	}

	if _, err := st.pool.Exec(ctx, insert, "prn-ns-install", "ns-install", nil); err != nil {
		t.Fatalf("insert with a NULL namespace: %v", err)
	}

	const update = "UPDATE principals SET namespace = $1 WHERE id = 'prn-ns-install'"

	for _, value := range []string{"", "no-such-namespace"} {
		_, err := st.pool.Exec(ctx, update, value)
		if err == nil || !strings.Contains(err.Error(), "principals_namespace_fkey") {
			t.Errorf("update to namespace %q: err = %v, want a refusal by the foreign key", value, err)
		}
	}
}
