package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/agent/agenttest"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// connectStepTriggers maps each step of the connect suite to the function
// and the trigger that break the insert into the table of that step.
func connectStepTriggers() map[string]string {
	return map[string]string{
		"principal": `CREATE FUNCTION break_connect_principal() RETURNS trigger
LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'principal insert broken by the test'; END $$;
CREATE TRIGGER break_connect_principal BEFORE INSERT ON principals
FOR EACH ROW EXECUTE FUNCTION break_connect_principal();`,
		"sponsor": `CREATE FUNCTION break_connect_sponsor() RETURNS trigger
LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'sponsor insert broken by the test'; END $$;
CREATE TRIGGER break_connect_sponsor BEFORE INSERT ON agent_sponsor
FOR EACH ROW EXECUTE FUNCTION break_connect_sponsor();`,
		"record": `CREATE FUNCTION break_connect_record() RETURNS trigger
LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'agent record insert broken by the test'; END $$;
CREATE TRIGGER break_connect_record BEFORE INSERT ON agent_record
FOR EACH ROW EXECUTE FUNCTION break_connect_record();`,
		"grant": `CREATE FUNCTION break_connect_grant() RETURNS trigger
LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'grant insert broken by the test'; END $$;
CREATE TRIGGER break_connect_grant BEFORE INSERT ON grants
FOR EACH ROW EXECUTE FUNCTION break_connect_grant();`,
		"entry": `CREATE FUNCTION break_connect_entry() RETURNS trigger
LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'audit append broken by the test'; END $$;
CREATE TRIGGER break_connect_entry BEFORE INSERT ON audit_entries
FOR EACH ROW EXECUTE FUNCTION break_connect_entry();`,
	}
}

// TestConnectStoreConformance runs the connect store suite: one transaction
// for the principal, the sponsors, the agent record, the ceiling grants and
// the audit entries.
func TestConnectStoreConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	agenttest.ConnectStoreSuite(t, func(t *testing.T) agenttest.ConnectStoreHarness {
		t.Helper()

		schemaURL := isolatedURL(t, base)
		st := openURL(t, schemaURL)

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

				execRawSQL(t, schemaURL, trigger)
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
