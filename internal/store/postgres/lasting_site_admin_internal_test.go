package postgres

import (
	"testing"

	"opendustpan.org/opendustpan/internal/store/storetest"
)

// TestLastingAdministratorConformance runs the suite of the site administrator
// that must remain.
func TestLastingAdministratorConformance(t *testing.T) {
	t.Parallel()

	newHarness := func(t *testing.T) storetest.LastingAdministratorHarness {
		t.Helper()

		st := openChangeOrderStore(t)

		return storetest.LastingAdministratorHarness{
			Store:          st,
			Providers:      st,
			Settings:       st.SettingStore(),
			Classification: st,
			SetFacts:       st.SetSignInFacts,
			ClaimTx:        claimRunner{s: st}.InTx,
			ExecForTest: func(t *testing.T, statement string) {
				t.Helper()

				if err := st.ExecForTest(t.Context(), statement); err != nil {
					t.Fatalf("seed: %v", err)
				}
			},
		}
	}

	storetest.RunLastingAdministrator(t, newHarness)
	storetest.RunLastingAdministratorWrites(t, newHarness)
	storetest.RunLastingAdministratorSignIn(t, newHarness)
	storetest.RunLastingAdministratorProviderKinds(t, newHarness)
	storetest.RunLastingAdministratorAfterReach(t, newHarness)
	storetest.RunLastingAdministratorRecovery(t, newHarness)
	storetest.RunDamagedProviderLeft(t, newHarness)
	storetest.RunLastingAdministratorWarning(t, newHarness)
	storetest.RunSignInFactsInParallel(t, newHarness)
}
