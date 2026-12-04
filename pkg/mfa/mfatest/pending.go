package mfatest

import "testing"

// pendingCase is one case of the recovery-code and pending sign-in suites.
type pendingCase struct {
	name string
	test func(t *testing.T, s Store)
}

// skipCase skips a case that has no adapter yet.
func skipCase(t *testing.T, _ Store) {
	t.Helper()
	t.Skip("no adapter implements the recovery code and pending sign-in ports yet")
}

// recoveryNames lists the RecoveryCodeStore cases in run order.
func recoveryNames() []string {
	return []string{
		"a replace stores the digests and deletes the earlier set",
		"a replace with a count other than RecoveryCodeCount fails with ErrInvalid",
		"a code works once and the count of codes left goes down",
		"a code of another person fails with ErrNotFound",
		"two uses of one code at the same time: one wins",
	}
}

// pendingNames lists the PendingStore and shared cases in run order.
func pendingNames() []string {
	return []string{
		"a created pending sign-in reads back by its digest",
		"a pending sign-in after its expiry fails with ErrNotFound",
		"each failure counts and the failure at the limit makes it void",
		"a pending sign-in that is void fails with ErrVoid and counts nothing",
		"concurrent failures never pass PendingMaxFailures",
		"a complete makes the session, deletes the pending sign-in and appends one entry in one transaction",
		"a second complete fails with ErrNotFound and makes no session",
		"a complete whose session write fails keeps the pending sign-in",
		"a complete for a session of another person fails with ErrInvalid",
		"a session from CompletePending reads back through session.Store and meets each check of CreateSession",
		"a complete of a void pending sign-in fails with ErrVoid",
		"two completes at the same time: one wins and one session exists",
		"a prune deletes the expired pending sign-ins only",
		"a change with an entry of another scope fails with audit.ErrInvalidEntry and changes nothing",
		"the store keeps the digest of a code and a pending secret, never the secret",
	}
}

func recoveryCaseNames() []string {
	return recoveryNames()
}

func pendingCaseNames() []string {
	return pendingNames()
}

func recoveryCases() []pendingCase {
	names := recoveryNames()
	cases := make([]pendingCase, 0, len(names))
	for _, n := range names {
		cases = append(cases, pendingCase{name: n, test: skipCase})
	}
	return cases
}

func pendingCases() []pendingCase {
	names := pendingNames()
	cases := make([]pendingCase, 0, len(names))
	for _, n := range names {
		cases = append(cases, pendingCase{name: n, test: skipCase})
	}
	return cases
}
