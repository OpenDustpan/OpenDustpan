package mfatest_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
)

// TestRunFake runs the suite against a fake store that keeps each rule.
func TestRunFake(t *testing.T) {
	t.Parallel()

	mfatest.Run(t, func(*testing.T) mfatest.Store { return newFakeStore() })
}

// TestCasesHaveTeeth checks that a store that breaks one rule fails the case
// of that rule.
func TestCasesHaveTeeth(t *testing.T) {
	t.Parallel()

	broken := []struct {
		name   string
		caseOf string
		f      fault
	}{
		{
			"a replace that keeps the earlier set",
			"a replace stores the digests and deletes the earlier set",
			replaceKeepsOld,
		},
		{
			"a replace of any count",
			"a replace with a count other than RecoveryCodeCount fails with ErrInvalid",
			replaceAnyCount,
		},
		{"a use that keeps the code", "a code works once and the count of codes left goes down", useKeepsCode},
		{"a use of the code of another person", "a code of another person fails with ErrNotFound", useAnyPerson},
		{"a use with a check and a write apart", "two uses of one code at the same time: one wins", racy},
		{
			"a pending sign-in that never expires",
			"a pending sign-in after its expiry fails with ErrNotFound",
			pendingNeverExpires,
		},
		{
			"a pending sign-in that never goes void",
			"each failure counts and the failure at the limit makes it void",
			failNeverVoid,
		},
		{
			"a failure that counts on a void pending sign-in",
			"a pending sign-in that is void fails with ErrVoid and counts nothing",
			failCountsVoid,
		},
		{"a failure with a check and a count apart", "concurrent failures never pass PendingMaxFailures", racy},
		{
			"a complete that keeps the pending sign-in",
			"a second complete fails with ErrNotFound and makes no session",
			completeKeepsPending,
		},
		{
			"a complete that appends no entry",
			"a complete makes the session, deletes the pending sign-in and appends one entry in one transaction",
			completeNoEntry,
		},
		{
			"a complete that drops the sign-in on error",
			"a complete whose session write fails keeps the pending sign-in",
			completeDropsOnError,
		},
		{
			"a complete for a session of another person",
			"a complete for a session of another person fails with ErrInvalid",
			completeOtherPerson,
		},
		{
			"a complete of a void pending sign-in",
			"a complete of a void pending sign-in fails with ErrVoid",
			completeVoid,
		},
		{
			"a prune that deletes each pending sign-in",
			"a prune deletes the expired pending sign-ins only",
			pruneAll,
		},
		{
			"an entry of another scope",
			"a change with an entry of another scope fails with audit.ErrInvalidEntry and changes nothing",
			anyScope,
		},
		{
			"a store that accepts a person that does not exist",
			"a pending sign-in or a replace for a person that does not exist fails with ErrInvalid",
			anyPerson,
		},
		{
			"a store that accepts a recovery code write for a principal that is not a person",
			"a replace or a use for a principal that is not a person fails with ErrInvalid and stores no code",
			anyKind,
		},
		{
			"a store that accepts a pending sign-in for a principal that is not a person",
			"a pending sign-in for a principal that is not a person fails with ErrInvalid and stores no row",
			anyKind,
		},
		{"a read that drops the row", "a created pending sign-in reads back by its digest", readDropsRow},
		{
			"a complete with a check and a write apart",
			"two completes at the same time: one wins and one session exists",
			racy,
		},
		{
			"a complete that skips the session checks",
			"a session from CompletePending reads back through session.Store and meets each check of " +
				"CreateSession",
			sessionUnchecked,
		},
		{
			"a store that also keys a pending sign-in by its secret",
			"the store keeps the digest of a code and a pending secret, never the secret",
			pendingKeyedBySecret,
		},
	}

	for _, b := range broken {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			err := mfatest.CheckCase(newFakeStore(b.f), b.caseOf)
			if err == nil {
				t.Fatalf("the case %q passes against a store that breaks its rule", b.caseOf)
			}

			// Any other error (an unknown case name, a store that fails to
			// start) says nothing about the teeth of the case.
			if !errors.Is(err, mfatest.ErrCaseFailed) {
				t.Fatalf("the case %q: got %v, want %v", b.caseOf, err, mfatest.ErrCaseFailed)
			}
		})
	}
}

// TestCheckCaseUnknown checks that a name that is not a case is an error.
func TestCheckCaseUnknown(t *testing.T) {
	t.Parallel()

	if err := mfatest.CheckCase(newFakeStore(), "no such case"); err == nil {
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
