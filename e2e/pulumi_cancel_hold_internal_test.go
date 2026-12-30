//go:build e2e

package e2e

import "testing"

// OpenStackHold stores the open hold of a lost job on the stack. The CLI
// test starts the update before this step so it tests cancel, not start.
func (e *Env) OpenStackHold(t *testing.T, stackID string) {
	t.Helper()

	const statement = `INSERT INTO change_holds
		(unit_id, cause, job_id, phase, namespace_id, tool, operation_id, claim_token,
		 started_at_ms, opened_at_ms, open_code)
		VALUES ($1, 'end-not-confirmed', 'job-lost', 0,
		 (SELECT id FROM namespaces WHERE name = $2), 'pulumi', 'op-lost', 1,
		 1, 2, 'lease-ended')`

	ctx := t.Context()
	var err error
	switch e.store {
	case StoreSQLite:
		_, err = e.openSQLite(t).ExecContext(ctx, statement, stackID, Namespace)
	case StorePostgres:
		_, err = e.openPostgres(ctx, t).Exec(ctx, statement, stackID, Namespace)
	default:
		t.Fatalf("unknown store: %s", e.store)
	}
	if err != nil {
		t.Fatalf("open the change hold: %v", err)
	}
}
