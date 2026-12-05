package mfatest

import "testing"

// CheckCase runs the one case of the recovery-code or pending sign-in
// suites that has the name against the store that newStore returns. A
// sensitivity test uses it to prove that the case fails on a store without
// the person-only check and passes on a store with it.
func CheckCase(t *testing.T, name string, newStore Factory) {
	t.Helper()

	if newStore == nil {
		t.Fatal("mfatest.CheckCase needs a store factory")
	}

	for _, c := range append(append([]pendingCase{}, recoveryCases()...), pendingCases()...) {
		if c.name != name {
			continue
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.test(t, newStore(t))
		})

		return
	}

	t.Fatalf("mfatest: no case named %q", name)
}
