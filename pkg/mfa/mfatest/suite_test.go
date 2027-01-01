package mfatest_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
)

// TestCaseNames checks that each case name of each suite is set and unique,
// because a subtest name that repeats hides a case.
func TestCaseNames(t *testing.T) {
	t.Parallel()

	suites := []struct {
		name  string
		names []string
	}{
		{name: "store", names: mfatest.CaseNames()},
		{name: "passkey store", names: mfatest.PasskeyCaseNames()},
		{name: "enrollment code store", names: mfatest.EnrollmentCaseNames()},
	}

	for _, s := range suites {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()

			if len(s.names) == 0 {
				t.Fatal("the suite has no case")
			}

			seen := make(map[string]bool, len(s.names))

			for _, name := range s.names {
				if name == "" {
					t.Fatal("a case has no name")
				}

				if seen[name] {
					t.Fatalf("the case name %q repeats", name)
				}

				seen[name] = true
			}
		})
	}
}

// TestStoreCasesPassOnTheFake proves that every case of Run passes against
// the in-memory store of the sensitivity tests, so that a case which fails
// there would stop an adapter at the first run.
func TestStoreCasesPassOnTheFake(t *testing.T) {
	t.Parallel()

	mfatest.Run(t, func(t *testing.T) mfatest.Store {
		t.Helper()

		return newFakeStore(true)
	})
}
