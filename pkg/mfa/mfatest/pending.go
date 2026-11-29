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
	test func(t caseT, s Store)
	name string
}

func storeCases() []storeCase {
	return []storeCase{
		// RecoveryCodeStore.
		{name: "a replace stores the digests and deletes the earlier set", test: testReplaceCodes},
		{name: "a replace with a count other than RecoveryCodeCount fails with ErrInvalid", test: testReplaceInvalid},
		{
			name: "a pending sign-in or a replace for a person that does not exist fails with ErrInvalid",
			test: testAbsentPerson,
		},
		{name: "a code works once and the count of codes left goes down", test: testCodeOnce},
		{name: "a code of another person fails with ErrNotFound", test: testCodeOther},
		{
			name: "a replace or a use for a principal that is not a person fails with ErrInvalid and stores no code",
			test: testRecoveryNotPerson,
		},
		{
			name: "a pending sign-in for a principal that is not a person fails with ErrInvalid and stores no row",
			test: testPendingNotPerson,
		},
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
func mustStorePerson(t caseT, s Store, n int) string {
	t.Helper()

	id := storePersonID(n)
	mustPrincipal(t, s, principalOf(id, "person"+strconv.Itoa(n), principal.KindPerson))

	return id
}

// codeSet returns RecoveryCodeCount digests of the codes of the set that is
// named name. The codes themselves are the texts that the digests are made
// of.
func codeSet(name string) []mfa.Digest {
	ds := make([]mfa.Digest, 0, mfa.RecoveryCodeCount)

	for i := range mfa.RecoveryCodeCount {
		ds = append(ds, mfa.DigestOf(codeText(name, i)))
	}

	return ds
}

// codeText returns the text of the code i of the set that is named name.
func codeText(name string, i int) []byte {
	return []byte("code-" + name + "-" + strconv.Itoa(i))
}

// codesObject returns the audit object of the recovery codes of a person.
func codesObject(personID string) string {
	return "recovery-codes:" + personID
}

// mustReplace stores the set that is named name for the person personID.
func mustReplace(t caseT, s Store, personID, name string, sec int) {
	t.Helper()

	e := entry(codesObject(personID), at(sec))
	if err := s.ReplaceRecoveryCodes(t.Context(), personID, codeSet(name), e); err != nil {
		t.Fatalf("replace the codes of %s with set %s: %v", personID, name, err)
	}
}

// useCode uses the code i of the set that is named name.
func useCode(t caseT, s Store, personID, name string, i int) (int, error) {
	t.Helper()

	e := entry(codesObject(personID), at(3))

	return s.UseRecoveryCode(t.Context(), personID, mfa.DigestOf(codeText(name, i)), e)
}

// wantLeft fails the test when the count of codes of the person is not n.
func wantLeft(t caseT, s Store, personID string, n int) {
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
		wg.Go(func() {
			<-start

			errs[i] = f(i)
		})
	}

	close(start)
	wg.Wait()

	return errs
}

// outcome is the count of the calls of a race that returned nil, and the
// count of those that returned the error that the race expects.
type outcome struct {
	passed   int
	refused  int
	unwanted int
}

// tally counts the results of a race: nil, the error want, and any other.
func tally(errs []error, want error) outcome {
	var o outcome

	for _, err := range errs {
		switch {
		case err == nil:
			o.passed++
		case errors.Is(err, want):
			o.refused++
		default:
			o.unwanted++
		}
	}

	return o
}

func testReplaceCodes(t caseT, s Store) {
	p := mustStorePerson(t, s, 1)
	mustReplace(t, s, p, "a", 1)
	wantLeft(t, s, p, mfa.RecoveryCodeCount)

	mustReplace(t, s, p, "b", 2)
	wantLeft(t, s, p, mfa.RecoveryCodeCount)

	_, err := useCode(t, s, p, "a", 0)
	wantErr(t, "a code of the earlier set", err, mfa.ErrNotFound)

	_, err = useCode(t, s, p, "b", 0)
	wantErr(t, "a code of the new set", err, nil)

	wantEntries(t, s, codesObject(p), 3)
}

func testReplaceInvalid(t caseT, s Store) {
	p := mustStorePerson(t, s, 1)
	mustReplace(t, s, p, "a", 1)

	full := codeSet("b")
	repeated := append([]mfa.Digest{}, full...)
	repeated[1] = repeated[0]

	cases := []struct {
		digests []mfa.Digest
		name    string
	}{
		{name: "no", digests: nil},
		{name: "nine", digests: full[:mfa.RecoveryCodeCount-1]},
		{name: "eleven", digests: append(append([]mfa.Digest{}, full...), mfa.DigestOf([]byte("extra")))},
		{name: "a repeated", digests: repeated},
	}

	for _, c := range cases {
		err := s.ReplaceRecoveryCodes(t.Context(), p, c.digests, entry(codesObject(p), at(2)))
		wantErr(t, "a replace with "+c.name+" digests", err, mfa.ErrInvalid)
	}

	// The earlier set and the one entry of the first replace stay.
	wantLeft(t, s, p, mfa.RecoveryCodeCount)
	wantEntries(t, s, codesObject(p), 1)

	_, err := useCode(t, s, p, "a", 0)
	wantErr(t, "a code of the earlier set after the refused replaces", err, nil)
}

func testAbsentPerson(t caseT, s Store) {
	absent := storePersonID(9)

	err := s.CreatePending(t.Context(), pendingOf(1, absent, 1), pendingDigest(1))
	wantErr(t, "a pending sign-in of a person that does not exist", err, mfa.ErrInvalid)

	_, err = readPending(t, s, 1, 2)
	wantErr(t, "the refused pending sign-in", err, mfa.ErrNotFound)

	err = s.ReplaceRecoveryCodes(t.Context(), absent, codeSet("a"), entry(codesObject(absent), at(1)))
	wantErr(t, "a replace for a person that does not exist", err, mfa.ErrInvalid)

	wantLeft(t, s, absent, 0)
	// The refused replace commits its denial entry.
	wantEntries(t, s, codesObject(absent), 1)
}

// notPersonIDs makes a principal of the kind agent and one of the kind service
// and returns their IDs and an ID that no principal has.
func notPersonIDs(t caseT, s Store) []string {
	t.Helper()

	agent, service, absent := "agt-1", "svc-1", storePersonID(9)

	mustPrincipal(t, s, principalOf(agent, "agent1", principal.KindAgent))
	mustPrincipal(t, s, principalOf(service, "service1", principal.KindService))

	return []string{agent, service, absent}
}

func testRecoveryNotPerson(t caseT, s Store) {
	for _, id := range notPersonIDs(t, s) {
		err := s.ReplaceRecoveryCodes(t.Context(), id, codeSet("a"), entry(codesObject(id), at(1)))
		wantErr(t, "a replace for "+id, err, mfa.ErrInvalid)
		wantErr(t, "a replace for "+id, err, principal.ErrNotFound)

		_, err = useCode(t, s, id, "a", 0)
		wantErr(t, "a use for "+id, err, mfa.ErrInvalid)
		wantErr(t, "a use for "+id, err, principal.ErrNotFound)

		wantLeft(t, s, id, 0)

		// Each refusal commits its denial entry: one for the replace, one for the use.
		wantEntries(t, s, codesObject(id), 2)
	}
}

func testPendingNotPerson(t caseT, s Store) {
	for i, id := range notPersonIDs(t, s) {
		n := i + 1

		err := s.CreatePending(t.Context(), pendingOf(n, id, 1), pendingDigest(n))
		wantErr(t, "a pending sign-in for "+id, err, mfa.ErrInvalid)
		wantErr(t, "a pending sign-in for "+id, err, principal.ErrNotFound)

		_, err = readPending(t, s, n, 2)
		wantErr(t, "the refused pending sign-in of "+id, err, mfa.ErrNotFound)
	}
}

func testCodeOnce(t caseT, s Store) {
	p := mustStorePerson(t, s, 1)
	mustReplace(t, s, p, "a", 1)

	left, err := useCode(t, s, p, "a", 3)
	wantErr(t, "a use", err, nil)

	if left != mfa.RecoveryCodeCount-1 {
		t.Fatalf("codes left after a use = %d, want %d", left, mfa.RecoveryCodeCount-1)
	}

	_, err = useCode(t, s, p, "a", 3)
	wantErr(t, "a second use", err, mfa.ErrNotFound)

	wantLeft(t, s, p, mfa.RecoveryCodeCount-1)
	// The replace and the one good use. The refused use appends nothing.
	wantEntries(t, s, codesObject(p), 2)
}

func testCodeOther(t caseT, s Store) {
	p1 := mustStorePerson(t, s, 1)
	p2 := mustStorePerson(t, s, 2)
	mustReplace(t, s, p1, "a", 1)

	_, err := useCode(t, s, p2, "a", 0)
	wantErr(t, "a code of another person", err, mfa.ErrNotFound)

	wantLeft(t, s, p1, mfa.RecoveryCodeCount)
	wantLeft(t, s, p2, 0)
	wantEntries(t, s, codesObject(p2), 0)
}

func testCodeRace(t caseT, s Store) {
	p := mustStorePerson(t, s, 1)
	mustReplace(t, s, p, "a", 1)

	errs := race(2, func(int) error {
		_, err := useCode(t, s, p, "a", 0)

		return err
	})

	if o := tally(errs, mfa.ErrNotFound); o.passed != 1 || o.refused != 1 {
		t.Fatalf("two uses: %+v (%v), want 1 passed and 1 refused", o, errs)
	}

	wantLeft(t, s, p, mfa.RecoveryCodeCount-1)
	wantEntries(t, s, codesObject(p), 2)
}

// pendingSecret returns the secret of the pending sign-in n. The browser
// holds it, and the store holds its digest.
func pendingSecret(n int) []byte {
	return []byte("pending-secret-" + strconv.Itoa(n))
}

// pendingDigest returns the digest of the secret of the pending sign-in n.
func pendingDigest(n int) mfa.Digest {
	return mfa.DigestOf(pendingSecret(n))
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
func mustPending(t caseT, s Store, n int, personID string, sec int) mfa.Pending {
	t.Helper()

	p := pendingOf(n, personID, sec)
	if err := s.CreatePending(t.Context(), p, pendingDigest(n)); err != nil {
		t.Fatalf("create pending sign-in %d: %v", n, err)
	}

	return p
}

// readPending reads the pending sign-in n at the second sec.
func readPending(t caseT, s Store, n, sec int) (mfa.Pending, error) {
	t.Helper()

	return s.PendingByDigest(t.Context(), pendingDigest(n), at(sec))
}

// failPending counts one failure on the pending sign-in n at the second sec.
func failPending(t caseT, s Store, n, sec int) (int, error) {
	t.Helper()

	return s.FailPending(t.Context(), pendingDigest(n), at(sec))
}

// makeVoid counts failures on the pending sign-in n up to the limit.
func makeVoid(t caseT, s Store, n int) {
	t.Helper()

	for range mfa.PendingMaxFailures {
		if _, err := failPending(t, s, n, 2); err != nil {
			t.Fatalf("a failure: %v", err)
		}
	}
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

// completeIn holds the three parts of a completion before NewCompletion
// checks them.
type completeIn struct {
	ses session.Session
	sd  session.Digest
	e   audit.Entry
}

// stdIn returns the parts of the completion of the person personID into the
// session n at the second sec.
func stdIn(n int, personID string, sec int) *completeIn {
	return &completeIn{
		ses: sessionOf(n, personID, sec),
		sd:  sessionDigest(n),
		e:   entry(sessionObject(n), at(sec)),
	}
}

// complete completes the pending sign-in pn at the second sec with in.
func complete(t caseT, s Store, pn, sec int, in *completeIn) (mfa.Pending, error) {
	t.Helper()

	c, err := mfa.NewCompletion(in.ses, in.sd, in.e)
	if err != nil {
		t.Fatalf("make the completion: %v", err)
	}

	return s.CompletePending(t.Context(), pendingDigest(pn), at(sec), c)
}

// wantSamePending fails the test when got is not want.
func wantSamePending(t caseT, what string, got, want mfa.Pending) {
	t.Helper()

	same := got.ID == want.ID && got.PersonID == want.PersonID && got.Method == want.Method &&
		got.SourceIP == want.SourceIP && got.UserAgent == want.UserAgent && got.Failures == want.Failures &&
		got.EnrollsOnly == want.EnrollsOnly && got.CreatedAt.Equal(want.CreatedAt) &&
		got.ExpiresAt.Equal(want.ExpiresAt) && got.FirstAt.Equal(want.FirstAt)
	if !same {
		t.Fatalf("%s: got %+v, want %+v", what, got, want)
	}
}

// wantPending fails the test unless the pending sign-in n reads back as want.
func wantPending(t caseT, s Store, n int, what string, want mfa.Pending) {
	t.Helper()

	got, err := readPending(t, s, n, 6)
	wantErr(t, what, err, nil)
	wantSamePending(t, what, got, want)
}

// wantNoSession fails the test when the session n exists.
func wantNoSession(t caseT, s Store, n int) {
	t.Helper()

	_, err := s.GetSession(t.Context(), "ses-"+strconv.Itoa(n))
	wantErr(t, "session "+strconv.Itoa(n), err, session.ErrNotFound)
}

func testPendingReads(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	want := mustPending(t, s, 1, person, 1)

	wantPending(t, s, 1, "a created pending sign-in", want)

	_, err := readPending(t, s, 2, 2)
	wantErr(t, "an unknown digest", err, mfa.ErrNotFound)

	err = s.CreatePending(t.Context(), pendingOf(2, person, 1), pendingDigest(1))
	wantErr(t, "a taken digest", err, mfa.ErrAlreadyExists)

	bad := pendingOf(3, person, 1)
	bad.Method = "saml"

	err = s.CreatePending(t.Context(), bad, pendingDigest(3))
	wantErr(t, "a hostile method", err, mfa.ErrInvalid)

	_, err = readPending(t, s, 3, 2)
	wantErr(t, "a refused pending sign-in", err, mfa.ErrNotFound)
}

func testPendingExpired(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	p := mustPending(t, s, 1, person, 1)
	d := pendingDigest(1)

	_, err := s.PendingByDigest(t.Context(), d, p.ExpiresAt.Add(-time.Millisecond))
	wantErr(t, "one millisecond before the expiry", err, nil)

	_, err = s.PendingByDigest(t.Context(), d, p.ExpiresAt)
	wantErr(t, "a read at the expiry", err, mfa.ErrNotFound)

	_, err = s.FailPending(t.Context(), d, p.ExpiresAt)
	wantErr(t, "a failure at the expiry", err, mfa.ErrNotFound)
}

func testPendingFailures(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)

	for i := 1; i <= mfa.PendingMaxFailures; i++ {
		n, err := failPending(t, s, 1, 2)
		wantErr(t, "failure "+strconv.Itoa(i), err, nil)

		if n != i {
			t.Fatalf("failure %d returned the count %d", i, n)
		}
	}

	_, err := readPending(t, s, 1, 2)
	wantErr(t, "a read after the failures at the limit", err, mfa.ErrVoid)
}

func testPendingVoid(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)
	makeVoid(t, s, 1)

	// The port gives no read of the count of a void sign-in, so the case
	// checks the count that FailPending returns: 0, because it counts
	// nothing.
	for i := range 3 {
		n, err := failPending(t, s, 1, 3+i)
		wantErr(t, "a failure of a void pending sign-in", err, mfa.ErrVoid)

		if n != 0 {
			t.Fatalf("a failure %d of a void pending sign-in returned the count %d, want 0", i+1, n)
		}
	}

	// The sign-in is void at the limit, and it stays void.
	_, err := readPending(t, s, 1, 2)
	wantErr(t, "a read of a void pending sign-in", err, mfa.ErrVoid)
}

func testPendingFailureRace(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)

	const callers = 3 * mfa.PendingMaxFailures

	errs := race(callers, func(int) error {
		_, err := failPending(t, s, 1, 2)

		return err
	})

	o := tally(errs, mfa.ErrVoid)
	if o.passed != mfa.PendingMaxFailures || o.refused != callers-mfa.PendingMaxFailures {
		t.Fatalf("%d concurrent failures: %+v (%v), want %d passed and %d refused", callers, o, errs,
			mfa.PendingMaxFailures, callers-mfa.PendingMaxFailures)
	}
}

func testCompleteOnce(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	want := mustPending(t, s, 1, person, 1)

	got, err := complete(t, s, 1, 5, stdIn(1, person, 5))
	wantErr(t, "a complete", err, nil)
	wantSamePending(t, "the completed pending sign-in", got, want)

	_, err = readPending(t, s, 1, 6)
	wantErr(t, "a read after the complete", err, mfa.ErrNotFound)

	_, err = s.GetSession(t.Context(), "ses-1")
	wantErr(t, "the session after the complete", err, nil)

	wantEntries(t, s, sessionObject(1), 1)
}

func testCompleteTwice(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)

	_, err := complete(t, s, 1, 5, stdIn(1, person, 5))
	wantErr(t, "the first complete", err, nil)

	_, err = complete(t, s, 1, 6, stdIn(2, person, 6))
	wantErr(t, "the second complete", err, mfa.ErrNotFound)

	wantNoSession(t, s, 2)
	wantEntries(t, s, sessionObject(2), 0)
}

func testCompleteSessionFails(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	want := mustPending(t, s, 1, person, 1)

	// A session with this ID exists, so the write of the new session fails.
	blocker := stdIn(1, person, 2)
	blocker.sd = sessionDigest(9)

	err := s.CreateSession(t.Context(), blocker.ses, blocker.sd, entry(sessionObject(9), at(2)))
	wantErr(t, "the session that blocks the ID", err, nil)

	_, err = complete(t, s, 1, 5, stdIn(1, person, 5))
	wantErr(t, "a complete with a taken session ID", err, session.ErrAlreadyExists)

	// The pending sign-in is as it was, with no failure counted.
	wantPending(t, s, 1, "the pending sign-in after the failed complete", want)
	wantEntries(t, s, sessionObject(1), 0)
}

func testCompleteOtherPerson(t caseT, s Store) {
	p1 := mustStorePerson(t, s, 1)
	p2 := mustStorePerson(t, s, 2)
	want := mustPending(t, s, 1, p1, 1)

	_, err := complete(t, s, 1, 5, stdIn(1, p2, 5))
	wantErr(t, "a complete with a session of another person", err, mfa.ErrInvalid)

	wantPending(t, s, 1, "the pending sign-in after the refused complete", want)
	wantNoSession(t, s, 1)
	wantEntries(t, s, sessionObject(1), 0)
}

func testCompleteSessionChecks(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	want := mustPending(t, s, 1, person, 1)

	// Each check of session.Store.CreateSession refuses the complete and
	// keeps the pending sign-in.
	badID := stdIn(1, person, 5)
	badID.ses.ID = "x-1"

	_, err := complete(t, s, 1, 5, badID)
	wantErr(t, "a session with a bad ID", err, session.ErrInvalid)

	late := stdIn(1, person, 5)
	late.ses.AuthTime = at(9)

	_, err = complete(t, s, 1, 5, late)
	wantErr(t, "a session that authenticated after its creation", err, session.ErrInvalid)

	wantPending(t, s, 1, "the pending sign-in after the refused completes", want)

	_, err = complete(t, s, 1, 5, stdIn(1, person, 5))
	wantErr(t, "a good complete", err, nil)

	wantSessionReads(t, s, stdIn(1, person, 5))
	wantSessionRefusals(t, s, person)
}

// wantSessionReads fails the test unless the session of in reads back by its
// ID and by its digest.
func wantSessionReads(t caseT, s Store, in *completeIn) {
	t.Helper()

	got, err := s.GetSession(t.Context(), in.ses.ID)
	wantErr(t, "a read of the session", err, nil)

	if got.PrincipalID != in.ses.PrincipalID || got.Provider != in.ses.Provider ||
		!got.CreatedAt.Equal(in.ses.CreatedAt) || !got.AuthTime.Equal(in.ses.AuthTime) ||
		got.SourceIP != in.ses.SourceIP || got.UserAgent != in.ses.UserAgent {
		t.Fatalf("the session reads back as %+v, want %+v", got, in.ses)
	}

	m, err := s.GetSessionByDigest(t.Context(), in.sd)
	wantErr(t, "a read of the session by its digest", err, nil)

	if m.Session.ID != in.ses.ID {
		t.Fatalf("the digest finds session %q, want %q", m.Session.ID, in.ses.ID)
	}
}

// wantSessionRefusals fails the test unless a complete is refused for a
// session digest that is taken, and for a person who is disabled. The
// session ses-1 and its digest exist already.
func wantSessionRefusals(t caseT, s Store, person string) {
	t.Helper()

	mustPending(t, s, 2, person, 6)

	taken := stdIn(2, person, 7)
	taken.sd = sessionDigest(1)

	_, err := complete(t, s, 2, 7, taken)
	wantErr(t, "a session digest that is taken", err, session.ErrAlreadyExists)

	err = s.DisablePrincipal(t.Context(), person, entry(principal.Ref(person), at(8)))
	wantErr(t, "a disable of the person", err, nil)

	_, err = complete(t, s, 2, 9, stdIn(2, person, 9))
	wantErr(t, "a complete for a disabled person", err, session.ErrPrincipalDisabled)

	wantNoSession(t, s, 2)
}

func testCompleteVoid(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)
	makeVoid(t, s, 1)

	_, err := complete(t, s, 1, 5, stdIn(1, person, 5))
	wantErr(t, "a complete of a void pending sign-in", err, mfa.ErrVoid)

	wantNoSession(t, s, 1)
	wantEntries(t, s, sessionObject(1), 0)
}

func testCompleteRace(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 1)

	errs := race(2, func(i int) error {
		_, err := complete(t, s, 1, 5, stdIn(i+1, person, 5))

		return err
	})

	if o := tally(errs, mfa.ErrNotFound); o.passed != 1 || o.refused != 1 {
		t.Fatalf("two completes: %+v (%v), want 1 passed and 1 refused", o, errs)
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

func testPrune(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	mustPending(t, s, 1, person, 0)
	late := mustPending(t, s, 2, person, 1000)

	pruneAt := at(0).Add(mfa.PendingLifetime)

	n, err := s.PrunePending(t.Context(), pruneAt)
	wantErr(t, "a prune", err, nil)

	if n != 1 {
		t.Fatalf("a prune deleted %d, want 1", n)
	}

	// The second prune finds nothing: the first one deleted the row, and the
	// live one stays.
	n, err = s.PrunePending(t.Context(), pruneAt)
	wantErr(t, "a second prune", err, nil)

	if n != 0 {
		t.Fatalf("the second prune deleted %d, want 0", n)
	}

	wantPending(t, s, 2, "the live pending sign-in after the prune", late)
}

func testStoreOtherScope(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	mustReplace(t, s, person, "a", 1)
	want := mustPending(t, s, 1, person, 1)
	foreign := otherScope(codesObject(person), at(2))

	err := s.ReplaceRecoveryCodes(t.Context(), person, codeSet("b"), foreign)
	wantErr(t, "a replace with an entry of another scope", err, audit.ErrInvalidEntry)

	_, err = s.UseRecoveryCode(t.Context(), person, mfa.DigestOf(codeText("a", 0)), foreign)
	wantErr(t, "a use with an entry of another scope", err, audit.ErrInvalidEntry)

	in := stdIn(1, person, 5)
	in.e = otherScope(sessionObject(1), at(5))

	_, err = complete(t, s, 1, 5, in)
	wantErr(t, "a complete with an entry of another scope", err, audit.ErrInvalidEntry)

	// Nothing changed: the first set works, the second does not, and the
	// pending sign-in has no session.
	wantLeft(t, s, person, mfa.RecoveryCodeCount)

	_, err = useCode(t, s, person, "b", 0)
	wantErr(t, "a code of the refused set", err, mfa.ErrNotFound)

	wantPending(t, s, 1, "the pending sign-in after the refused complete", want)
	wantNoSession(t, s, 1)
	wantEntries(t, s, sessionObject(1), 0)
	wantEntries(t, s, codesObject(person), 1)
}

// testDigestOnly checks what the port shows of the rule that a store keeps
// the digest and never the secret: the key of each record is the digest, so
// the secret itself, as the bytes of a key, finds nothing. The adapters also
// read each row of their tables in their own tests, because the port gives
// no read of a row.
func testDigestOnly(t caseT, s Store) {
	person := mustStorePerson(t, s, 1)
	mustReplace(t, s, person, "a", 1)
	mustPending(t, s, 1, person, 1)

	var secretAsKey, codeAsKey mfa.Digest

	copy(secretAsKey[:], pendingSecret(1))
	copy(codeAsKey[:], codeText("a", 0))

	_, err := s.PendingByDigest(t.Context(), secretAsKey, at(2))
	wantErr(t, "the secret as a key", err, mfa.ErrNotFound)

	_, err = s.UseRecoveryCode(t.Context(), person, codeAsKey, entry(codesObject(person), at(3)))
	wantErr(t, "a code as a key", err, mfa.ErrNotFound)

	wantLeft(t, s, person, mfa.RecoveryCodeCount)
}
