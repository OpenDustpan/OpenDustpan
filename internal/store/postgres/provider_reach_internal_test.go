package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/storetest"
)

// TestProviderReachConformance runs the suite of the check of the caller in the
// create and the change of a sign-in provider.
func TestProviderReachConformance(t *testing.T) {
	t.Parallel()

	storetest.RunProviderReach(t, func(t *testing.T) storetest.ProviderReachHarness {
		t.Helper()

		st := openChangeOrderStore(t)

		return storetest.ProviderReachHarness{
			Store: st,
			ExecForTest: func(t *testing.T, statement string) {
				t.Helper()

				if err := st.ExecForTest(t.Context(), statement); err != nil {
					t.Fatalf("seed: %v", err)
				}
			},
		}
	})
}
