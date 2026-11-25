package mfatest_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
)

// TestRunFake runs the suite against a fake store that keeps each rule.
func TestRunFake(t *testing.T) {
	t.Parallel()

	mfatest.Run(t, func(*testing.T) mfatest.Store { return newFakeStore(faults{}) })
}

// TestCasesHaveTeeth checks that a store that breaks one rule fails the case
// of that rule.
func TestCasesHaveTeeth(t *testing.T) {
	t.Parallel()

	broken := []struct {
		name   string
		caseOf string
		f      faults
	}{
		{"a replace that keeps the earlier set", "a replace stores the digests and deletes the earlier set", faults{replaceKeepsOld: true}},
		{"a replace of any count", "a replace with a count other than RecoveryCodeCount fails with ErrInvalid", faults{replaceAnyCount: true}},
		{"a use that keeps the code", "a code works once and the count of codes left goes down", faults{useKeepsCode: true}},
		{"a use of the code of another person", "a code of another person fails with ErrNotFound", faults{useAnyPerson: true}},
		{"a use with a check and a write apart", "two uses of one code at the same time: one wins", faults{racy: true}},
		{"a pending sign-in that never expires", "a pending sign-in after its expiry fails with ErrNotFound", faults{pendingNeverExpires: true}},
		{"a pending sign-in that never goes void", "each failure counts and the failure at the limit makes it void", faults{failNeverVoid: true}},
		{"a failure with a check and a write apart", "concurrent failures never pass PendingMaxFailures", faults{racy: true}},
		{"a complete that keeps the pending sign-in", "a second complete fails with ErrNotFound and makes no session", faults{completeKeepsPending: true}},
		{"a complete that appends no entry", "a complete makes the session, deletes the pending sign-in and appends one entry in one transaction", faults{completeNoEntry: true}},
		{"a complete that drops the sign-in on error", "a complete whose session write fails keeps the pending sign-in", faults{completeDropsOnError: true}},
		{"a complete for a session of another person", "a complete for a session of another person fails with ErrInvalid", faults{completeOtherPerson: true}},
		{"a complete of a void pending sign-in", "a complete of a void pending sign-in fails with ErrVoid", faults{completeVoid: true}},
		{"a prune that deletes each pending sign-in", "a prune deletes the expired pending sign-ins only", faults{pruneAll: true}},
		{"an entry of another scope", "a change with an entry of another scope fails with audit.ErrInvalidEntry and changes nothing", faults{anyScope: true}},
	}

	for _, b := range broken {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			if err := mfatest.CheckCase(t.Context(), newFakeStore(b.f), b.caseOf); err == nil {
				t.Fatalf("the case %q passes against a store that breaks its rule", b.caseOf)
			}
		})
	}
}

// TestCheckCaseUnknown checks that a name that is not a case is an error.
func TestCheckCaseUnknown(t *testing.T) {
	t.Parallel()

	if err := mfatest.CheckCase(t.Context(), newFakeStore(faults{}), "no such case"); err == nil {
		t.Fatal("an unknown case name passes")
	}
}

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
