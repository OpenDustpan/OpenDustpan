package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// TestLastingAdministratorConformance runs the suite of the site administrator
// that must remain.
func TestLastingAdministratorConformance(t *testing.T) {
	t.Parallel()

	storetest.RunLastingAdministrator(t, func(t *testing.T) storetest.LastingAdministratorHarness {
		t.Helper()

		st := openChangeOrderStore(t)

		return storetest.LastingAdministratorHarness{
			Store: st, Providers: st,
			Exec: func(t *testing.T, statement string) {
				t.Helper()

				if err := st.ExecForTest(t.Context(), statement); err != nil {
					t.Fatalf("seed: %v", err)
				}
			},
		}
	})
}
