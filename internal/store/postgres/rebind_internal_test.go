package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/internal/dirrebind/dirrebindtest"
)

// TestDirectoryRebindConformance runs the suite of the rebind of an LDAP
// provider and of a lost record.
func TestDirectoryRebindConformance(t *testing.T) {
	t.Parallel()

	dirrebindtest.Run(t, func(t *testing.T) dirrebindtest.Harness {
		t.Helper()

		st := openChangeOrderStore(t)

		return dirrebindtest.Harness{
			Store: st, Rebinder: st, Outbox: st.Notifications(), Audit: st, State: st,
			Exec: func(t *testing.T, statement string) {
				t.Helper()

				if err := st.ExecForTest(t.Context(), statement); err != nil {
					t.Fatalf("seed: %v", err)
				}
			},
		}
	})
}
