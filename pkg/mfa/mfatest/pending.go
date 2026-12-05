package mfatest

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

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

// recoveryCases returns the cases of the recovery-code suite, in the order
// of the run.
func recoveryCases() []pendingCase {
	return []pendingCase{
		{name: "a replace stores the digests and deletes the earlier set", test: skipCase},
		{name: "a replace with a count other than RecoveryCodeCount fails with ErrInvalid", test: skipCase},
		{name: "a code works once and the count of codes left goes down", test: skipCase},
		{name: "a code of another person fails with ErrNotFound", test: skipCase},
		{name: "two uses of one code at the same time: one wins", test: skipCase},
		{
			name: "a replace or a use for a principal that is not a person or does not exist fails with " +
				"ErrInvalid, stores nothing and appends one denial entry",
			test: testRecoveryNotPerson,
		},
	}
}

// pendingCases returns the cases of the pending sign-in suite, in the order
// of the run.
func pendingCases() []pendingCase {
	return []pendingCase{
		{name: "a created pending sign-in reads back by its digest", test: skipCase},
		{name: "a pending sign-in after its expiry fails with ErrNotFound", test: skipCase},
		{name: "each failure counts and the failure at the limit makes it void", test: skipCase},
		{name: "a pending sign-in that is void fails with ErrVoid and counts nothing", test: skipCase},
		{name: "concurrent failures never pass PendingMaxFailures", test: skipCase},
		{
			name: "a complete makes the session, deletes the pending sign-in and appends one entry in one transaction",
			test: skipCase,
		},
		{name: "a second complete fails with ErrNotFound and makes no session", test: skipCase},
		{name: "a complete whose session write fails keeps the pending sign-in", test: skipCase},
		{name: "a complete for a session of another person fails with ErrInvalid", test: skipCase},
		{
			name: "a session from CompletePending reads back through session.Store and meets each check of CreateSession",
			test: skipCase,
		},
		{
			name: "a complete with a nil completion fails with ErrInvalid and keeps the pending sign-in",
			test: testCompleteNil,
		},
		{
			name: "a complete with a zero completion fails with ErrInvalid and keeps the pending sign-in",
			test: testCompleteZero,
		},
		{name: "a complete of a void pending sign-in fails with ErrVoid", test: skipCase},
		{name: "two completes at the same time: one wins and one session exists", test: skipCase},
		{name: "a prune deletes the expired pending sign-ins only", test: skipCase},
		{
			name: "a change with an entry of another scope fails with audit.ErrInvalidEntry and changes nothing",
			test: skipCase,
		},
		{name: "the store keeps the digest of a code and a pending secret, never the secret", test: skipCase},
		{
			name: "a created pending sign-in of a principal that is not a person or does not exist fails " +
				"with ErrInvalid and stores nothing",
			test: testPendingNotPerson,
		},
	}
}

// namesOfCases returns the names of cases, in their order.
func namesOfCases(cases []pendingCase) []string {
	names := make([]string, 0, len(cases))

	for _, c := range cases {
		names = append(names, c.name)
	}

	return names
}

func recoveryCaseNames() []string {
	return namesOfCases(recoveryCases())
}

func pendingCaseNames() []string {
	return namesOfCases(pendingCases())
}

// testRecoveryNotPerson proves that a replace and a use for a principal
// that is not a person, or that does not exist, are refused with
// mfa.ErrInvalid wrapped with principal.ErrNotFound, store no code and
// append one denial entry each.
func testRecoveryNotPerson(t *testing.T, s Store) {
	t.Helper()

	mustPrincipal(t, s, principalOf("prn-svc", "service-1", principal.KindService))
	mustPrincipal(t, s, principalOf("prn-agent", principal.AgentSubject, principal.KindAgent))

	ds := recoveryDigests()

	for i, id := range []string{"prn-svc", "prn-agent", "prn-missing"} {
		replaceObject := "recovery:refuse-replace-" + strconv.Itoa(i)
		err := s.ReplaceRecoveryCodes(t.Context(), id, ds, denialEntry(replaceObject, at(40)))
		wantPersonRefusal(t, "replace for "+id, err, mfa.ErrInvalid)
		wantOneDenial(t, s, replaceObject)

		useObject := "recovery:refuse-use-" + strconv.Itoa(i)
		_, err = s.UseRecoveryCode(t.Context(), id, ds[0], denialEntry(useObject, at(41)))
		wantPersonRefusal(t, "use for "+id, err, mfa.ErrInvalid)
		wantOneDenial(t, s, useObject)

		if left, err := s.RecoveryCodesLeft(t.Context(), id); err != nil || left != 0 {
			t.Fatalf("codes left of %s after the refusals = %d, %v; want 0, nil", id, left, err)
		}
	}
}

// testPendingNotPerson proves that a created pending sign-in of a
// principal that is not a person, or that does not exist, is refused with
// mfa.ErrInvalid wrapped with principal.ErrNotFound and stores no row.
// The refusal writes no entry: CreatePending has no entry parameter.
func testPendingNotPerson(t *testing.T, s Store) {
	t.Helper()

	mustPrincipal(t, s, principalOf("prn-svc", "service-1", principal.KindService))
	mustPrincipal(t, s, principalOf("prn-agent", principal.AgentSubject, principal.KindAgent))

	for i, id := range []string{"prn-svc", "prn-agent", "prn-missing"} {
		d := pendingDigest(i)

		err := s.CreatePending(t.Context(), pendingOf(i, id), d)
		wantPersonRefusal(t, "create for "+id, err, mfa.ErrInvalid)

		if _, err := s.PendingByDigest(t.Context(), d, at(60)); !errors.Is(err, mfa.ErrNotFound) {
			t.Fatalf("pending of %s after the refusal: err = %v, want ErrNotFound", id, err)
		}
	}
}

// testCompleteNil proves that a complete with a nil completion fails with
// mfa.ErrInvalid, makes no panic and keeps the pending sign-in as it was.
func testCompleteNil(t *testing.T, s Store) {
	t.Helper()

	mustPrincipal(t, s, principalOf("prn-person", "person-1", principal.KindPerson))

	d := pendingDigest(0)
	if err := s.CreatePending(t.Context(), pendingOf(0, "prn-person"), d); err != nil {
		t.Fatalf("create pending: %v", err)
	}

	if _, err := s.CompletePending(t.Context(), d, at(1), nil); !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("complete with a nil completion: err = %v, want ErrInvalid", err)
	}

	if _, err := s.PendingByDigest(t.Context(), d, at(1)); err != nil {
		t.Fatalf("pending sign-in after the refusal: err = %v, want nil", err)
	}
}

// testCompleteZero proves that a complete with a zero completion, a value
// that skips mfa.NewCompletion, fails with mfa.ErrInvalid and keeps the
// pending sign-in as it was. The suite has no reader of sessions, so it
// cannot read that no session exists; the port promises the refusal before
// any write.
func testCompleteZero(t *testing.T, s Store) {
	t.Helper()

	mustPrincipal(t, s, principalOf("prn-person", "person-1", principal.KindPerson))

	d := pendingDigest(0)
	if err := s.CreatePending(t.Context(), pendingOf(0, "prn-person"), d); err != nil {
		t.Fatalf("create pending: %v", err)
	}

	if _, err := s.CompletePending(t.Context(), d, at(1), new(mfa.Completion)); !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("complete with a zero completion: err = %v, want ErrInvalid", err)
	}

	if _, err := s.PendingByDigest(t.Context(), d, at(1)); err != nil {
		t.Fatalf("pending sign-in after the refusal: err = %v, want nil", err)
	}
}

// recoveryDigests returns the RecoveryCodeCount distinct digests that a
// replace stores.
func recoveryDigests() []mfa.Digest {
	ds := make([]mfa.Digest, 0, mfa.RecoveryCodeCount)

	for i := range mfa.RecoveryCodeCount {
		ds = append(ds, mfa.DigestOf([]byte("recovery-code-"+strconv.Itoa(i))))
	}

	return ds
}

// pendingOf returns a valid pending sign-in psi-<n> of the person personID,
// created at the fixed time of at(0).
func pendingOf(n int, personID string) mfa.Pending {
	return mfa.Pending{
		CreatedAt:   at(0),
		ExpiresAt:   at(0).Add(mfa.PendingLifetime),
		FirstAt:     at(0),
		ID:          mfa.PendingIDPrefix + strconv.Itoa(n),
		PersonID:    personID,
		Method:      mfa.FirstPassword,
		SourceIP:    "192.0.2.1",
		UserAgent:   "mfatest",
		Failures:    0,
		EnrollsOnly: false,
	}
}

// pendingDigest returns the digest that keys the pending sign-in n.
func pendingDigest(n int) mfa.Digest {
	return mfa.DigestOf([]byte("pending-secret-" + strconv.Itoa(n)))
}

// denialEntry returns the denial entry that a refusal appends, about
// object at when.
func denialEntry(object string, when time.Time) audit.Entry {
	e := entry(object, when)
	e.Kind = audit.KindSecurity
	e.Outcome = audit.OutcomeDenied

	return e
}

// wantPersonRefusal fails the test when err is not the refusal of the
// person-only rule: sentinel wrapped with principal.ErrNotFound.
func wantPersonRefusal(t *testing.T, what string, err, sentinel error) {
	t.Helper()

	if !errors.Is(err, sentinel) || !errors.Is(err, principal.ErrNotFound) {
		t.Fatalf("%s: err = %v, want %v wrapped with principal.ErrNotFound", what, err, sentinel)
	}
}

// wantOneDenial fails the test when the entries about object are not
// exactly one denied entry.
func wantOneDenial(t *testing.T, s audit.Store, object string) {
	t.Helper()

	got := entries(t, s, object)
	if len(got) != 1 || got[0].Outcome != audit.OutcomeDenied {
		t.Fatalf("entries about %s = %+v, want exactly one denied entry", object, got)
	}
}
