package mfatest

import (
	"crypto/sha256"
	"errors"
	"strconv"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// storeCase is one case of the Store suite: the recovery codes and the
// pending sign-ins.
type storeCase struct {
	test func(t T, s Store)
	name string
}

func storeCases() []storeCase {
	return []storeCase{
		// RecoveryCodeStore.
		{name: "a replace stores the digests and deletes the earlier set", test: testReplaceCodes},
		{name: "a replace with a count other than RecoveryCodeCount fails with ErrInvalid", test: testReplaceInvalid},
		{name: "a code works once and the count of codes left goes down", test: testCodeOnce},
		{name: "a code of another person fails with ErrNotFound", test: testCodeOther},
		{name: "two uses of one code at the same time: one wins", test: testCodeRace},
		// PendingStore.
		{name: "a created pending sign-in reads back by its digest", test: testPendingReads},
		{name: "a pending sign-in after its expiry fails with ErrNotFound", test: testPendingExpired},
		{name: "each failure counts and the failure at the limit makes it void", test: testPendingFailures},
		{name: "a pending sign-in that is void fails with ErrVoid and counts nothing", test: testPendingVoid},
		{name: "concurrent failures never pass PendingMaxFailures", test: testPendingFailureRace},
		{
			name: "a complete makes the session, deletes the pending sign-in and appends one entry in one transaction",
			test: testCompleteOnce,
		},
		{name: "a second complete fails with ErrNotFound and makes no session", test: testCompleteTwice},
		{name: "a complete whose session write fails keeps the pending sign-in", test: testCompleteSessionFails},
		{name: "a complete for a session of another person fails with ErrInvalid", test: testCompleteOtherPerson},
		{
			name: "a session from CompletePending reads back through session.Store and meets each check of " +
				"CreateSession",
			test: testCompleteSessionChecks,
		},
		{name: "a complete of a void pending sign-in fails with ErrVoid", test: testCompleteVoid},
		{name: "two completes at the same time: one wins and one session exists", test: testCompleteRace},
		{name: "a prune deletes the expired pending sign-ins only", test: testPrune},
		// All ports.
		{
			name: "a change with an entry of another scope fails with audit.ErrInvalidEntry and changes nothing",
			test: testStoreOtherScope,
		},
		{name: "the store keeps the digest of a code and a pending secret, never the secret", test: testDigestOnly},
	}
}

// storePersonID returns the person prn-<n> of the Store suite.
func storePersonID(n int) string {
	return "prn-" + strconv.Itoa(n)
}

// mustStorePerson creates the person prn-<n>.
func mustStorePerson(t T, s Store, n int) string {
	t.Helper()

	id := storePersonID(n)
	mustPrincipal(t, s, principalOf(id, "person"+strconv.Itoa(n), principal.KindPerson))

	return id
}

// codeSet returns RecoveryCodeCount digests of the codes of the set named
// set. The codes themselves are the strings that the digests are made of.
func codeSet(set string) []mfa.Digest {
	ds := make([]mfa.Digest, 0, mfa.RecoveryCodeCount)

	for i := range mfa.RecoveryCodeCount {
		ds = append(ds, mfa.DigestOf(codeText(set, i)))
	}

	return ds
}

// codeText returns the text of the code i of the set named set.
func codeText(set string, i int) []byte {
	return []byte("code-" + set + "-" + strconv.Itoa(i))
}

// codesObject returns the audit object of the recovery codes of a person.
func codesObject(personID string) string {
	return "recovery-codes:" + personID
}

// mustReplace stores the set set for the person personID.
func mustReplace(t T, s Store, personID, set string, sec int) {
	t.Helper()

	if err := s.ReplaceRecoveryCodes(t.Context(), personID, codeSet(set), entry(codesObject(personID), at(sec))); err != nil {
		t.Fatalf("replace the codes of %s with set %s: %v", personID, set, err)
	}
}

// wantLeft fails the test when the count of codes of the person is not n.
func wantLeft(t T, s Store, personID string, n int) {
	t.Helper()

	got, err := s.RecoveryCodesLeft(t.Context(), personID)
	if err != nil {
		t.Fatalf("codes left of %s: %v", personID, err)
	}

	if got != n {
		t.Fatalf("codes left of %s = %d, want %d", personID, got, n)
	}
}

// race runs f n times at the same time and returns the errors in the order of
// the calls.
func race(n int, f func(i int) error) []error {
	errs := make([]error, n)
	start := make(chan struct{})

	var wg sync.WaitGroup

	for i := range n {
		wg.Add(1)

		go func() {
			defer wg.Done()

			<-start

			errs[i] = f(i)
		}()
	}

	close(start)
	wg.Wait()

	return errs
}

// countErrs returns how many of errs are nil and how many match want.
func countErrs(errs []error, want error) (ok, matched int) {
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case errors.Is(err, want):
			matched++
		}
	}

	return ok, matched
}

func testReplaceCodes(t T, s Store) {
	p := mustStorePerson(t, s, 1)
	mustReplace(t, s, p, "a", 1)
	wantLeft(t, s, p, mfa.RecoveryCodeCount)

	mustReplace(t, s, p, "b", 2)
	wantLeft(t, s, p, mfa.RecoveryCodeCount)

	if _, err := s.UseRecoveryCode(t.Context(), p, mfa.DigestOf(codeText("a", 0)), entry(codesObject(p), at(3))); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("a code of the earlier set: err = %v, want ErrNotFound", err)
	}

	if _, err := s.UseRecoveryCode(t.Context(), p, mfa.DigestOf(codeText("b", 0)), entry(codesObject(p), at(4))); err != nil {
		t.Fatalf("a code of the new set: %v", err)
	}

	wantEntries(t, s, codesObject(p), 3)
}

func testReplaceInvalid(t T, s Store) {
	p := mustStorePerson(t, s, 1)
	mustReplace(t, s, p, "a", 1)

	full := codeSet("b")
	dup := append([]mfa.Digest{}, full...)
	dup[1] = dup[0]

	cases := map[string][]mfa.Digest{
		"none":       nil,
		"nine":       full[:mfa.RecoveryCodeCount-1],
		"eleven":     append(append([]mfa.Digest{}, full...), mfa.DigestOf([]byte("extra"))),
		"a repeated": dup,
	}

	for name, ds := range cases {
		err := s.ReplaceRecoveryCodes(t.Context(), p, ds, entry(codesObject(p), at(2)))
		if !errors.Is(err, mfa.ErrInvalid) {
			t.Fatalf("a replace with %s digests: err = %v, want ErrInvalid", name, err)
		}
	}

	// The earlier set and the one entry of the first replace stay.
	wantLeft(t, s, p, mfa.RecoveryCodeCount)
	wantEntries(t, s, codesObject(p), 1)

	if _, err := s.UseRecoveryCode(t.Context(), p, mfa.DigestOf(codeText("a", 0)), entry(codesObject(p), at(3))); err != nil {
		t.Fatalf("a code of the earlier set after the refused replaces: %v", err)
	}
}

func testCodeOnce(t T, s Store) {
	p := mustStorePerson(t, s, 1)
	mustReplace(t, s, p, "a", 1)

	d := mfa.DigestOf(codeText("a", 3))

	left, err := s.UseRecoveryCode(t.Context(), p, d, entry(codesObject(p), at(2)))
	if err != nil {
		t.Fatalf("use a code: %v", err)
	}

	if left != mfa.RecoveryCodeCount-1 {
		t.Fatalf("codes left after a use = %d, want %d", left, mfa.RecoveryCodeCount-1)
	}

	if _, err := s.UseRecoveryCode(t.Context(), p, d, entry(codesObject(p), at(3))); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("a second use: err = %v, want ErrNotFound", err)
	}

	wantLeft(t, s, p, mfa.RecoveryCodeCount-1)
	// The replace and the one good use. The refused use appends nothing.
	wantEntries(t, s, codesObject(p), 2)
}

func testCodeOther(t T, s Store) {
	p1 := mustStorePerson(t, s, 1)
	p2 := mustStorePerson(t, s, 2)
	mustReplace(t, s, p1, "a", 1)

	d := mfa.DigestOf(codeText("a", 0))

	if _, err := s.UseRecoveryCode(t.Context(), p2, d, entry(codesObject(p2), at(2))); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("a code of another person: err = %v, want ErrNotFound", err)
	}

	wantLeft(t, s, p1, mfa.RecoveryCodeCount)
	wantLeft(t, s, p2, 0)
	wantEntries(t, s, codesObject(p2), 0)
}

func testCodeRace(t T, s Store) {
	p := mustStorePerson(t, s, 1)
	mustReplace(t, s, p, "a", 1)

	d := mfa.DigestOf(codeText("a", 0))
	errs := race(2, func(i int) error {
		_, err := s.UseRecoveryCode(t.Context(), p, d, entry(codesObject(p), at(2+i)))

		return err
	})

	if ok, lost := countErrs(errs, mfa.ErrNotFound); ok != 1 || lost != 1 {
		t.Fatalf("two uses: %d won and %d got ErrNotFound (%v), want 1 and 1", ok, lost, errs)
	}

	wantLeft(t, s, p, mfa.RecoveryCodeCount-1)
	wantEntries(t, s, codesObject(p), 2)
}

// pendingSecret returns the secret of the pending sign-in n. The browser
// holds it, and the store holds its digest.
func pendingSecret(n int) []byte {
	return []byte("pending-secret-" + strconv.Itoa(n))
}

// pendingOf returns a valid pending sign-in psi-<n> of the person personID,
// created at the second sec.
func pendingOf(n int, personID string, sec int) mfa.Pending {
	return mfa.Pending{
		CreatedAt:   at(sec),
		ExpiresAt:   at(sec).Add(mfa.PendingLifetime),
		FirstAt:     at(sec),
		ID:          mfa.PendingIDPrefix + strconv.Itoa(n),
		PersonID:    personID,
		Method:      mfa.FirstPassword,
		SourceIP:    "192.0.2.7",
		UserAgent:   "mfatest agent",
		Failures:    0,
		EnrollsOnly: n%2 == 0,
	}
}

// mustPending stores the pending sign-in n of the person personID.
func mustPending(t T, s Store, n int, personID string, sec int) mfa.Pending {
	t.Helper()

	p := pendingOf(n, personID, sec)
	if err := s.CreatePending(t.Context(), p, mfa.DigestOf(pendingSecret(n))); err != nil {
		t.Fatalf("create pending sign-in %d: %v", n, err)
	}

	return p
}

// pendingDigest returns the digest of the secret of the pending sign-in n.
func pendingDigest(n int) mfa.Digest {
	return mfa.DigestOf(pendingSecret(n))
}

// sessionOf returns a valid new session ses-<n> of the person personID.
func sessionOf(n int, personID string, sec int) session.Session {
	return session.Session{
		CreatedAt:   at(sec),
		LastSeenAt:  at(sec),
		AuthTime:    at(sec),
		EndedAt:     time.Time{},
		ID:          "ses-" + strconv.Itoa(n),
		PrincipalID: personID,
		Provider:    "password",
		EndReason:   "",
		SourceIP:    "192.0.2.7",
		UserAgent:   "mfatest agent",
		Generation:  0,
	}
}

// sessionDigest returns the digest of the secret of the session n.
func sessionDigest(n int) session.Digest {
	return session.Digest(sha256.Sum256([]byte("session-secret-" + strconv.Itoa(n))))
}

// sessionObject returns the audit object of the session n.
func sessionObject(n int) string {
	return "session:ses-" + strconv.Itoa(n)
}

// wantSamePending fails the test when got is not want.
func wantSamePending(t T, what string, got, want mfa.Pending) {
	t.Helper()

	same := got.ID == want.ID && got.PersonID == want.PersonID && got.Method == want.Method &&
		got.SourceIP == want.SourceIP && got.UserAgent == want.UserAgent && got.Failures == want.Failures &&
		got.EnrollsOnly == want.EnrollsOnly && got.CreatedAt.Equal(want.CreatedAt) &&
		got.ExpiresAt.Equal(want.ExpiresAt) && got.FirstAt.Equal(want.FirstAt)
	if !same {
		t.Fatalf("%s: got %+v, want %+v", what, got, want)
	}
}

// wantNoSession fails the test when the session n exists.
func wantNoSession(t T, s Store, n int) {
	t.Helper()

	if _, err := s.GetSession(t.Context(), "ses-"+strconv.Itoa(n)); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("session %d: err = %v, want ErrNotFound", n, err)
	}
}

func testPendingReads(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	want := mustPending(t, s, 1, person, 1)

	got, err := s.PendingByDigest(t.Context(), pendingDigest(1), at(2))
	if err != nil {
		t.Fatalf("read the pending sign-in: %v", err)
	}

	wantSamePending(t, "a created pending sign-in", got, want)

	if _, err := s.PendingByDigest(t.Context(), pendingDigest(2), at(2)); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("an unknown digest: err = %v, want ErrNotFound", err)
	}

	if err := s.CreatePending(t.Context(), pendingOf(2, person, 1), pendingDigest(1)); !errors.Is(err, mfa.ErrAlreadyExists) {
		t.Fatalf("a taken digest: err = %v, want ErrAlreadyExists", err)
	}

	bad := pendingOf(3, person, 1)
	bad.Method = "saml"

	if err := s.CreatePending(t.Context(), bad, pendingDigest(3)); !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("a hostile method: err = %v, want ErrInvalid", err)
	}

	if _, err := s.PendingByDigest(t.Context(), pendingDigest(3), at(2)); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("a refused pending sign-in is stored: err = %v", err)
	}
}

func testPendingExpired(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	p := mustPending(t, s, 1, person, 1)

	if _, err := s.PendingByDigest(t.Context(), pendingDigest(1), p.ExpiresAt.Add(-time.Millisecond)); err != nil {
		t.Fatalf("one millisecond before the expiry: %v", err)
	}

	if _, err := s.PendingByDigest(t.Context(), pendingDigest(1), p.ExpiresAt); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("at the expiry: err = %v, want ErrNotFound", err)
	}

	if _, err := s.FailPending(t.Context(), pendingDigest(1), p.ExpiresAt); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("a failure at the expiry: err = %v, want ErrNotFound", err)
	}
}

func testPendingFailures(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)

	for i := 1; i <= mfa.PendingMaxFailures; i++ {
		n, err := s.FailPending(t.Context(), pendingDigest(1), at(2))
		if err != nil {
			t.Fatalf("failure %d: %v", i, err)
		}

		if n != i {
			t.Fatalf("failure %d returned the count %d", i, n)
		}
	}

	if _, err := s.PendingByDigest(t.Context(), pendingDigest(1), at(2)); !errors.Is(err, mfa.ErrVoid) {
		t.Fatalf("after %d failures: err = %v, want ErrVoid", mfa.PendingMaxFailures, err)
	}
}

func testPendingVoid(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)

	for range mfa.PendingMaxFailures {
		if _, err := s.FailPending(t.Context(), pendingDigest(1), at(2)); err != nil {
			t.Fatalf("failure: %v", err)
		}
	}

	for i := range 3 {
		if _, err := s.FailPending(t.Context(), pendingDigest(1), at(3+i)); !errors.Is(err, mfa.ErrVoid) {
			t.Fatalf("a failure of a void pending sign-in: err = %v, want ErrVoid", err)
		}
	}

	// The count did not pass the limit: the sign-in is void at the limit.
	if _, err := s.PendingByDigest(t.Context(), pendingDigest(1), at(2)); !errors.Is(err, mfa.ErrVoid) {
		t.Fatalf("a read of a void pending sign-in: err = %v, want ErrVoid", err)
	}
}

func testPendingFailureRace(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)

	const callers = 3 * mfa.PendingMaxFailures

	errs := race(callers, func(int) error {
		_, err := s.FailPending(t.Context(), pendingDigest(1), at(2))

		return err
	})

	ok, void := countErrs(errs, mfa.ErrVoid)
	if ok != mfa.PendingMaxFailures || void != callers-mfa.PendingMaxFailures {
		t.Fatalf("%d concurrent failures: %d passed and %d got ErrVoid (%v), want %d and %d", callers, ok, void, errs,
			mfa.PendingMaxFailures, callers-mfa.PendingMaxFailures)
	}
}

func testCompleteOnce(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	want := mustPending(t, s, 1, person, 1)
	ses := sessionOf(1, person, 5)

	got, err := s.CompletePending(t.Context(), pendingDigest(1), at(5), ses, sessionDigest(1), entry(sessionObject(1), at(5)))
	if err != nil {
		t.Fatalf("complete: %v", err)
	}

	wantSamePending(t, "the completed pending sign-in", got, want)

	if _, err := s.PendingByDigest(t.Context(), pendingDigest(1), at(6)); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("the pending sign-in after the complete: err = %v, want ErrNotFound", err)
	}

	if _, err := s.GetSession(t.Context(), ses.ID); err != nil {
		t.Fatalf("the session after the complete: %v", err)
	}

	wantEntries(t, s, sessionObject(1), 1)
}

func testCompleteTwice(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)

	if _, err := s.CompletePending(t.Context(), pendingDigest(1), at(5), sessionOf(1, person, 5), sessionDigest(1), entry(sessionObject(1), at(5))); err != nil {
		t.Fatalf("first complete: %v", err)
	}

	_, err := s.CompletePending(t.Context(), pendingDigest(1), at(6), sessionOf(2, person, 6), sessionDigest(2), entry(sessionObject(2), at(6)))
	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("second complete: err = %v, want ErrNotFound", err)
	}

	wantNoSession(t, s, 2)
	wantEntries(t, s, sessionObject(2), 0)
}

func testCompleteSessionFails(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	want := mustPending(t, s, 1, person, 1)

	// A session with this ID exists, so the write of the new session fails.
	if err := s.CreateSession(t.Context(), sessionOf(1, person, 2), sessionDigest(9), entry(sessionObject(9), at(2))); err != nil {
		t.Fatalf("create the session that blocks the ID: %v", err)
	}

	_, err := s.CompletePending(t.Context(), pendingDigest(1), at(5), sessionOf(1, person, 5), sessionDigest(1), entry(sessionObject(1), at(5)))
	if !errors.Is(err, session.ErrAlreadyExists) {
		t.Fatalf("complete with a taken session ID: err = %v, want session.ErrAlreadyExists", err)
	}

	got, err := s.PendingByDigest(t.Context(), pendingDigest(1), at(6))
	if err != nil {
		t.Fatalf("the pending sign-in after the failed complete: %v", err)
	}

	wantSamePending(t, "the pending sign-in after the failed complete", got, want)
	wantEntries(t, s, sessionObject(1), 0)

	// A failed write counts no failure either.
	if got.Failures != 0 {
		t.Fatalf("failures after the failed complete = %d, want 0", got.Failures)
	}
}

func testCompleteOtherPerson(t T, s Store) {
	p1 := mustStorePerson(t, s, 1)
	p2 := mustStorePerson(t, s, 2)
	mustPending(t, s, 1, p1, 1)

	_, err := s.CompletePending(t.Context(), pendingDigest(1), at(5), sessionOf(1, p2, 5), sessionDigest(1), entry(sessionObject(1), at(5)))
	if !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("complete with a session of another person: err = %v, want ErrInvalid", err)
	}

	if _, err := s.PendingByDigest(t.Context(), pendingDigest(1), at(6)); err != nil {
		t.Fatalf("the pending sign-in after the refused complete: %v", err)
	}

	wantNoSession(t, s, 1)
	wantEntries(t, s, sessionObject(1), 0)
}

func testCompleteSessionChecks(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)

	// Each check of session.Store.CreateSession refuses the complete and
	// keeps the pending sign-in.
	bad := sessionOf(1, person, 5)
	bad.ID = "x-1"

	_, err := s.CompletePending(t.Context(), pendingDigest(1), at(5), bad, sessionDigest(1), entry(sessionObject(1), at(5)))
	if !errors.Is(err, session.ErrInvalid) {
		t.Fatalf("a session with a bad ID: err = %v, want session.ErrInvalid", err)
	}

	late := sessionOf(1, person, 5)
	late.AuthTime = at(9)

	_, err = s.CompletePending(t.Context(), pendingDigest(1), at(5), late, sessionDigest(1), entry(sessionObject(1), at(5)))
	if !errors.Is(err, session.ErrInvalid) {
		t.Fatalf("a session that authenticated after its creation: err = %v, want session.ErrInvalid", err)
	}

	if _, err := s.PendingByDigest(t.Context(), pendingDigest(1), at(6)); err != nil {
		t.Fatalf("the pending sign-in after the refused completes: %v", err)
	}

	good := sessionOf(1, person, 5)

	if _, err := s.CompletePending(t.Context(), pendingDigest(1), at(5), good, sessionDigest(1), entry(sessionObject(1), at(5))); err != nil {
		t.Fatalf("complete: %v", err)
	}

	got, err := s.GetSession(t.Context(), good.ID)
	if err != nil {
		t.Fatalf("read the session: %v", err)
	}

	if got.PrincipalID != good.PrincipalID || got.Provider != good.Provider || !got.CreatedAt.Equal(good.CreatedAt) ||
		!got.AuthTime.Equal(good.AuthTime) || got.SourceIP != good.SourceIP || got.UserAgent != good.UserAgent {
		t.Fatalf("the session reads back as %+v, want %+v", got, good)
	}

	if m, err := s.GetSessionByDigest(t.Context(), sessionDigest(1)); err != nil || m.Session.ID != good.ID {
		t.Fatalf("read the session by its digest: %+v, %v", m, err)
	}

	// The digest of a session secret is taken: the same code as CreateSession
	// refuses it.
	mustPending(t, s, 2, person, 6)

	_, err = s.CompletePending(t.Context(), pendingDigest(2), at(7), sessionOf(2, person, 7), sessionDigest(1), entry(sessionObject(2), at(7)))
	if !errors.Is(err, session.ErrAlreadyExists) {
		t.Fatalf("a session digest that is taken: err = %v, want session.ErrAlreadyExists", err)
	}

	// A disabled person gets no session.
	if err := s.DisablePrincipal(t.Context(), person, entry(principal.Ref(person), at(8))); err != nil {
		t.Fatalf("disable the person: %v", err)
	}

	_, err = s.CompletePending(t.Context(), pendingDigest(2), at(9), sessionOf(2, person, 9), sessionDigest(2), entry(sessionObject(2), at(9)))
	if !errors.Is(err, session.ErrPrincipalDisabled) {
		t.Fatalf("a disabled person: err = %v, want session.ErrPrincipalDisabled", err)
	}

	wantNoSession(t, s, 2)
}

func testCompleteVoid(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)

	for range mfa.PendingMaxFailures {
		if _, err := s.FailPending(t.Context(), pendingDigest(1), at(2)); err != nil {
			t.Fatalf("failure: %v", err)
		}
	}

	_, err := s.CompletePending(t.Context(), pendingDigest(1), at(5), sessionOf(1, person, 5), sessionDigest(1), entry(sessionObject(1), at(5)))
	if !errors.Is(err, mfa.ErrVoid) {
		t.Fatalf("complete of a void pending sign-in: err = %v, want ErrVoid", err)
	}

	wantNoSession(t, s, 1)
	wantEntries(t, s, sessionObject(1), 0)
}

func testCompleteRace(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)

	errs := race(2, func(i int) error {
		n := i + 1
		_, err := s.CompletePending(t.Context(), pendingDigest(1), at(5), sessionOf(n, person, 5), sessionDigest(n), entry(sessionObject(n), at(5)))

		return err
	})

	if ok, lost := countErrs(errs, mfa.ErrNotFound); ok != 1 || lost != 1 {
		t.Fatalf("two completes: %d won and %d got ErrNotFound (%v), want 1 and 1", ok, lost, errs)
	}

	made := 0

	for n := 1; n <= 2; n++ {
		if _, err := s.GetSession(t.Context(), "ses-"+strconv.Itoa(n)); err == nil {
			made++
		}
	}

	if made != 1 {
		t.Fatalf("%d sessions exist, want 1", made)
	}
}

func testPrune(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 0)
	late := mustPending(t, s, 2, person, 1000)

	pruneAt := at(0).Add(mfa.PendingLifetime)

	n, err := s.PrunePending(t.Context(), pruneAt)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}

	if n != 1 {
		t.Fatalf("prune deleted %d, want 1", n)
	}

	// The second prune finds nothing: the first one deleted the row, and the
	// live one stays.
	if n, err := s.PrunePending(t.Context(), pruneAt); err != nil || n != 0 {
		t.Fatalf("second prune deleted %d, err %v, want 0", n, err)
	}

	got, err := s.PendingByDigest(t.Context(), pendingDigest(2), pruneAt)
	if err != nil {
		t.Fatalf("the live pending sign-in after the prune: %v", err)
	}

	wantSamePending(t, "the live pending sign-in", got, late)
}

func testStoreOtherScope(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	mustReplace(t, s, person, "a", 1)
	want := mustPending(t, s, 1, person, 1)

	err := s.ReplaceRecoveryCodes(t.Context(), person, codeSet("b"), otherScope(codesObject(person), at(2)))
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("a replace with an entry of another scope: err = %v, want audit.ErrInvalidEntry", err)
	}

	_, err = s.UseRecoveryCode(t.Context(), person, mfa.DigestOf(codeText("a", 0)), otherScope(codesObject(person), at(2)))
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("a use with an entry of another scope: err = %v, want audit.ErrInvalidEntry", err)
	}

	_, err = s.CompletePending(t.Context(), pendingDigest(1), at(5), sessionOf(1, person, 5), sessionDigest(1), otherScope(sessionObject(1), at(5)))
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("a complete with an entry of another scope: err = %v, want audit.ErrInvalidEntry", err)
	}

	// Nothing changed: the first set works, the second does not, and the
	// pending sign-in has no session.
	wantLeft(t, s, person, mfa.RecoveryCodeCount)

	if _, err := s.UseRecoveryCode(t.Context(), person, mfa.DigestOf(codeText("b", 0)), entry(codesObject(person), at(3))); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("a code of the refused set: err = %v, want ErrNotFound", err)
	}

	got, err := s.PendingByDigest(t.Context(), pendingDigest(1), at(6))
	if err != nil {
		t.Fatalf("the pending sign-in after the refused complete: %v", err)
	}

	wantSamePending(t, "the pending sign-in after the refused complete", got, want)
	wantNoSession(t, s, 1)
	wantEntries(t, s, sessionObject(1), 0)
	wantEntries(t, s, codesObject(person), 1)
}

func testDigestOnly(t T, s Store) {
	person := mustStorePerson(t, s, 1)
	mustReplace(t, s, person, "a", 1)
	mustPending(t, s, 1, person, 1)

	// The key of each record is the digest. The secret itself, as bytes of
	// the key, finds nothing: a store that kept the secret as the key would
	// answer.
	var asKey mfa.Digest

	copy(asKey[:], pendingSecret(1))

	if _, err := s.PendingByDigest(t.Context(), asKey, at(2)); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("the secret as a key: err = %v, want ErrNotFound", err)
	}

	var codeAsKey mfa.Digest

	copy(codeAsKey[:], codeText("a", 0))

	if _, err := s.UseRecoveryCode(t.Context(), person, codeAsKey, entry(codesObject(person), at(3))); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("a code as a key: err = %v, want ErrNotFound", err)
	}

	wantLeft(t, s, person, mfa.RecoveryCodeCount)
}
