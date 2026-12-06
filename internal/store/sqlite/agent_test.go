package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/agent/agenttest"
	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// connectStepTriggers maps each step of the connect suite to the trigger
// that breaks the insert into the table of that step.
func connectStepTriggers() map[string]string {
	return map[string]string{
		"principal": `CREATE TRIGGER break_connect_principal BEFORE INSERT ON principals
BEGIN SELECT RAISE(ABORT, 'principal insert broken by the test'); END`,
		"sponsor": `CREATE TRIGGER break_connect_sponsor BEFORE INSERT ON agent_sponsor
BEGIN SELECT RAISE(ABORT, 'sponsor insert broken by the test'); END`,
		"record": `CREATE TRIGGER break_connect_record BEFORE INSERT ON agent_record
BEGIN SELECT RAISE(ABORT, 'agent record insert broken by the test'); END`,
		"grant": `CREATE TRIGGER break_connect_grant BEFORE INSERT ON grants
BEGIN SELECT RAISE(ABORT, 'grant insert broken by the test'); END`,
		"entry": `CREATE TRIGGER break_connect_entry BEFORE INSERT ON audit_entries
BEGIN SELECT RAISE(ABORT, 'audit append broken by the test'); END`,
	}
}

// TestConnectStoreConformance runs the connect store suite: one transaction
// for the principal, the sponsors, the agent record, the ceiling grants and
// the audit entries.
func TestConnectStoreConformance(t *testing.T) {
	t.Parallel()

	agenttest.ConnectStoreSuite(t, func(t *testing.T) agenttest.ConnectStoreHarness {
		t.Helper()

		st := open(t)

		return agenttest.ConnectStoreHarness{
			Connect:    st,
			Records:    st,
			Agents:     st,
			Grants:     st,
			Entries:    st,
			Namespaces: st,
			FailAt: func(t *testing.T, step string) {
				t.Helper()

				trigger, ok := connectStepTriggers()[step]
				if !ok {
					t.Fatalf("FailAt(%q): no trigger for this step", step)
				}

				if _, err := sqlite.DB(st).ExecContext(t.Context(), trigger); err != nil {
					t.Fatalf("break the connect step %s: %v", step, err)
				}
			},
			SeedGrant: func(t *testing.T, g access.Grant, e audit.Entry) {
				t.Helper()

				seedErr := st.CreateGrant(
					t.Context(), g, namespace.Fence{Namespace: "", FailoverVersion: 0}, e, nil,
				)
				if seedErr != nil {
					t.Fatalf("CreateGrant(%s) = %v, want nil", g.ID, seedErr)
				}
			},
			SeedAgentRecord: nil,
		}
	})
}
