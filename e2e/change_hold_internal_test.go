//go:build e2e

package e2e

import "testing"

// OpenUnitHold stores the open hold of a lost job after the client takes
// the lock. The subtest closes the connection before the binary restarts.
func (e *Env) OpenUnitHold(t *testing.T, unitID, tool string) {
	t.Helper()

	if UseBinaryServer() {
		e.StopServer(t.Context(), t)
	}
	t.Run("open hold", func(t *testing.T) {
		e.insertOpenHold(t, unitID, tool)
	})
	if UseBinaryServer() {
		e.StartServer(t.Context(), t)
	}
}

// insertOpenHold writes one row for the unit under test.
func (e *Env) insertOpenHold(t *testing.T, unitID, tool string) {
	t.Helper()

	const statement = `INSERT INTO change_holds
		(unit_id, cause, job_id, phase, namespace_id, tool, operation_id, claim_token,
		 started_at_ms, opened_at_ms, open_code)
		VALUES ($1, 'end-not-confirmed', 'job-lost', 0,
		 (SELECT id FROM namespaces WHERE name = $2), $3, 'op-lost', 1,
		 1, 2, 'lease-ended')`

	ctx := t.Context()
	var err error
	switch e.store {
	case StoreSQLite:
		_, err = e.openSQLite(t).ExecContext(ctx, statement, unitID, Namespace, tool)
	case StorePostgres:
		_, err = e.openPostgres(ctx, t).Exec(ctx, statement, unitID, Namespace, tool)
	default:
		t.Fatalf("unknown store: %s", e.store)
	}
	if err != nil {
		t.Fatalf("open the change hold: %v", err)
	}
}
