package stepuptest_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/stepup/stepuptest"
)

// TestCaseNames checks that each case name of each suite is set and unique,
// because a subtest name that repeats hides a case.
func TestCaseNames(t *testing.T) {
	t.Parallel()

	suites := []struct {
		name  string
		names []string
	}{
		{name: "store", names: stepuptest.CaseNames()},
		{name: "verifier", names: stepuptest.VerifierCaseNames()},
		{name: "totp", names: stepuptest.TOTPCaseNames()},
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

// TestCaseNamesAcrossSuites checks that no case name is in two suites, because
// the suites share one list of subtest names in a report.
func TestCaseNamesAcrossSuites(t *testing.T) {
	t.Parallel()

	owner := make(map[string]string)

	for suite, names := range map[string][]string{
		"store":    stepuptest.CaseNames(),
		"verifier": stepuptest.VerifierCaseNames(),
		"totp":     stepuptest.TOTPCaseNames(),
	} {
		for _, name := range names {
			if other, ok := owner[name]; ok {
				t.Fatalf("the case name %q is in the suites %s and %s", name, other, suite)
			}

			owner[name] = suite
		}
	}
}
