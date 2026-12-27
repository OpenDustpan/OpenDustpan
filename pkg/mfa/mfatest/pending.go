package mfatest

import (
	"crypto/sha256"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// pendingCase is one case of the recovery-code and pending sign-in suites.
type pendingCase struct {
	name string
	test func(t *testing.T, s Store)
}

// recoveryCases returns the cases of the recovery-code suite, in the order
// of the run.
func recoveryCases() []pendingCase {
	return []pendingCase{
		{name: "a replace stores the digests and deletes the earlier set", test: testRecoveryReplace},
		{name: "a replace with a count other than RecoveryCodeCount fails with ErrInvalid", test: testRecoveryCount},
		{name: "a code works once and the count of codes left goes down", test: testRecoveryUseOnce},
		{name: "a code of another person fails with ErrNotFound", test: testRecoveryOtherPerson},
		{name: "two uses of one code at the same time: one wins", test: testRecoveryConcurrent},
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
		{name: "a created pending sign-in reads back by its digest", test: testPendingReadBack},
		{name: "a pending sign-in after its expiry fails with ErrNotFound", test: testPendingExpiry},
		{name: "each failure counts and the failure at the limit makes it void", test: testPendingFailures},
		{name: "a pending sign-in that is void fails with ErrVoid and counts nothing", test: testPendingVoid},
		{
			name: "a fail of a pending sign-in appends one denial entry, counted or refused",
			test: testPendingFailDenial,
		},
		{name: "concurrent failures never pass PendingMaxFailures", test: testPendingConcurrentFailures},
		{
			name: "a complete makes the session, deletes the pending sign-in and appends one entry in one transaction",
			test: testPendingComplete,
		},
		{name: "a second complete fails with ErrNotFound and makes no session", test: testPendingSecondComplete},
		{name: "a complete whose session write fails keeps the pending sign-in", test: testPendingSessionWriteFails},
		{name: "a complete for a session of another person fails with ErrInvalid", test: testPendingOtherPersonSession},
		{
			name: "a complete for a person that was deleted during the pending sign-in fails with ErrInvalid " +
				"and keeps the pending sign-in",
			test: testPendingPersonDeleted,
		},
		{
			name: "a session from CompletePending reads back through session.Store and meets each check of CreateSession",
			test: testPendingSessionChecks,
		},
		{
			name: "a complete with a nil completion fails with ErrInvalid and keeps the pending sign-in",
			test: testCompleteNil,
		},
		{
			name: "a complete with a zero completion fails with ErrInvalid and keeps the pending sign-in",
			test: testCompleteZero,
		},
		{name: "a complete of a void pending sign-in fails with ErrVoid", test: testPendingCompleteVoid},
		{name: "two completes at the same time: one wins and one session exists", test: testPendingConcurrentComplete},
		{name: "a prune deletes the expired pending sign-ins only", test: testPendingPrune},
		{
			name: "a change with an entry of another scope fails with audit.ErrInvalidEntry and changes nothing",
			test: testScopeRefused,
		},
		{name: "the store keeps the digest of a code and a pending secret, never the secret", test: testDigestOnly},
		{
			name: "a created pending sign-in of a principal that is not a person or does not exist fails " +
				"with ErrInvalid, stores nothing and appends one denial entry",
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
		err := s.ReplaceRecoveryCodes(
			t.Context(),
			id,
			ds,
			entry(replaceObject, at(40)),
			denialEntry(replaceObject, at(40)),
		)
		wantPersonRefusal(t, "replace for "+id, err, mfa.ErrInvalid)
		wantOneDenial(t, s, replaceObject)

		useObject := "recovery:refuse-use-" + strconv.Itoa(i)
		_, err = s.UseRecoveryCode(
			t.Context(),
			id,
			ds[0],
			entry(useObject, at(41)),
			denialEntry(useObject, at(41)),
		)
		wantPersonRefusal(t, "use for "+id, err, mfa.ErrInvalid)
		wantOneDenial(t, s, useObject)

		if left, err := s.RecoveryCodesLeft(t.Context(), id); err != nil || left != 0 {
			t.Fatalf("codes left of %s after the refusals = %d, %v; want 0, nil", id, left, err)
		}
	}
}

// testPendingNotPerson proves that a created pending sign-in of a
// principal that is not a person, or that does not exist, is refused with
// mfa.ErrInvalid wrapped with principal.ErrNotFound, stores no row and
// appends one denial entry each.
func testPendingNotPerson(t *testing.T, s Store) {
	t.Helper()

	mustPrincipal(t, s, principalOf("prn-svc", "service-1", principal.KindService))
	mustPrincipal(t, s, principalOf("prn-agent", principal.AgentSubject, principal.KindAgent))

	for i, id := range []string{"prn-svc", "prn-agent", "prn-missing"} {
		d := pendingDigest(i)
		object := "pending:refuse-create-" + strconv.Itoa(i)

		err := createPending(t, s, pendingOf(i, id), d, object)
		wantPersonRefusal(t, "create for "+id, err, mfa.ErrInvalid)
		wantOneDenial(t, s, object)

		if _, err := s.PendingByDigest(t.Context(), d, at(60)); !errors.Is(err, mfa.ErrNotFound) {
			t.Fatalf("pending of %s after the refusal: err = %v, want ErrNotFound", id, err)
		}
	}
}

// testCompleteNil proves that a complete with a nil completion fails with
// mfa.ErrInvalid, makes no panic, appends one denial entry and keeps the
// pending sign-in as it was.
func testCompleteNil(t *testing.T, s Store) {
	t.Helper()

	d := mustCreatePending(t, s, 0, personID(t, s))

	if _, err := completePending(t, s, d, nil, "pending:complete-nil"); !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("complete with a nil completion: err = %v, want ErrInvalid", err)
	}

	wantOneDenial(t, s, "pending:complete-nil")

	if _, err := s.PendingByDigest(t.Context(), d, at(1)); err != nil {
		t.Fatalf("pending sign-in after the refusal: err = %v, want nil", err)
	}
}

// testCompleteZero proves that a complete with a zero completion, a value
// that skips mfa.NewCompletion, fails with mfa.ErrInvalid and keeps the
// pending sign-in as it was, with one denial entry. The suite has no reader
// of sessions, so it cannot read that no session exists; the port promises
// the refusal before any write.
func testCompleteZero(t *testing.T, s Store) {
	t.Helper()

	d := mustCreatePending(t, s, 0, personID(t, s))

	_, err := completePending(t, s, d, new(mfa.Completion), "pending:complete-zero")
	if !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("complete with a zero completion: err = %v, want ErrInvalid", err)
	}

	wantOneDenial(t, s, "pending:complete-zero")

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

// personID makes the person prn-person with the subject person-1 and returns
// its ID.
func personID(t *testing.T, s Store) string {
	t.Helper()

	mustPrincipal(t, s, principalOf("prn-person", "person-1", principal.KindPerson))

	return "prn-person"
}

// secondPerson makes the person prn-other with the subject person-2.
func secondPerson(t *testing.T, s Store) string {
	t.Helper()

	mustPrincipal(t, s, principalOf("prn-other", "person-2", principal.KindPerson))

	return "prn-other"
}

// recoveryDigestsOf returns RecoveryCodeCount distinct digests of the set
// named set.
func recoveryDigestsOf(set string) []mfa.Digest {
	ds := make([]mfa.Digest, 0, mfa.RecoveryCodeCount)

	for i := range mfa.RecoveryCodeCount {
		ds = append(ds, mfa.DigestOf([]byte("recovery-"+set+"-"+strconv.Itoa(i))))
	}

	return ds
}

// mustReplace stores the set ds for the person id.
func mustReplace(t *testing.T, s Store, id string, ds []mfa.Digest, object string) {
	t.Helper()

	err := s.ReplaceRecoveryCodes(
		t.Context(),
		id,
		ds,
		entry(object, at(10)),
		denialEntry(object, at(10)),
	)
	if err != nil {
		t.Fatalf("replace the codes of %s: %v", id, err)
	}
}

// wantLeft fails the test when the person id has not left codes.
func wantLeft(t *testing.T, s Store, id string, left int) {
	t.Helper()

	got, err := s.RecoveryCodesLeft(t.Context(), id)
	if err != nil || got != left {
		t.Fatalf("codes left of %s = %d, %v; want %d, nil", id, got, err, left)
	}
}

// createPending stores p keyed by d. A refusal stores the denial entry about
// object.
func createPending(t *testing.T, s Store, p mfa.Pending, d mfa.Digest, object string) error {
	t.Helper()

	return s.CreatePending(t.Context(), p, d, denialEntry(object, at(0)))
}

// completePending completes the pending sign-in d at the time at(2). A
// refusal stores the denial entry about object.
func completePending(t *testing.T, s Store, d mfa.Digest, c *mfa.Completion, object string) (mfa.Pending, error) {
	t.Helper()

	return s.CompletePending(t.Context(), d, at(2), c, denialEntry(object, at(2)))
}

// mustCreatePending stores the pending sign-in n of the person id.
func mustCreatePending(t *testing.T, s Store, n int, id string) mfa.Digest {
	t.Helper()

	d := pendingDigest(n)
	if err := createPending(t, s, pendingOf(n, id), d, "pending:create-"+strconv.Itoa(n)); err != nil {
		t.Fatalf("create pending %d: %v", n, err)
	}

	return d
}

// wantPending fails the test when the pending sign-in d is not readable at
// the time at(second).
func wantPending(t *testing.T, s Store, d mfa.Digest, second int) {
	t.Helper()

	if _, err := s.PendingByDigest(t.Context(), d, at(second)); err != nil {
		t.Fatalf("pending sign-in: err = %v, want nil", err)
	}
}

// completionOf builds the completion that makes the session n of the person
// id, with the audit entry about object.
func completionOf(t *testing.T, n int, id, object string) *mfa.Completion {
	t.Helper()

	return completionWith(t, sessionOf(n, id), sessionDigest(strconv.Itoa(n)), entry(object, at(2)))
}

// completionWith builds a completion from its three parts.
func completionWith(t *testing.T, s session.Session, sd session.Digest, e audit.Entry) *mfa.Completion {
	t.Helper()

	c, err := mfa.NewCompletion(s, sd, e)
	if err != nil {
		t.Fatalf("new completion: %v", err)
	}

	return &c
}

// sessionOf returns a valid new session ses-<n> of the person id.
func sessionOf(n int, id string) session.Session {
	return session.Session{
		CreatedAt:   at(1),
		LastSeenAt:  at(1),
		AuthTime:    at(1),
		EndedAt:     time.Time{},
		ID:          "ses-" + strconv.Itoa(n),
		PrincipalID: id,
		Provider:    "local",
		EndReason:   "", SignInReason: "",
		SourceIP:   "192.0.2.1",
		UserAgent:  "mfatest",
		Generation: 0,
	}
}

// flipped returns d with one bit changed.
func flipped(d mfa.Digest) mfa.Digest {
	d[0] ^= 1

	return d
}

func testRecoveryReplace(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	first, second := recoveryDigestsOf("a"), recoveryDigestsOf("b")

	mustReplace(t, s, id, first, "recovery:replace-1")
	wantLeft(t, s, id, mfa.RecoveryCodeCount)
	mustReplace(t, s, id, second, "recovery:replace-2")
	wantLeft(t, s, id, mfa.RecoveryCodeCount)

	_, err := s.UseRecoveryCode(
		t.Context(),
		id,
		first[0],
		entry("recovery:use-old", at(11)),
		denialEntry("recovery:use-old", at(11)),
	)

	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("use of a code of the earlier set: err = %v, want ErrNotFound", err)
	}

	wantOneDenial(t, s, "recovery:use-old")

	left, err := s.UseRecoveryCode(
		t.Context(),
		id,
		second[0],
		entry("recovery:use-new", at(12)),
		denialEntry("recovery:use-new", at(12)),
	)

	if err != nil || left != mfa.RecoveryCodeCount-1 {
		t.Fatalf("use of a code of the new set = %d, %v; want %d, nil", left, err, mfa.RecoveryCodeCount-1)
	}

	for _, object := range []string{"recovery:replace-1", "recovery:replace-2"} {
		if got := entries(t, s, object); len(got) != 1 {
			t.Fatalf("entries about %s = %d, want 1", object, len(got))
		}
	}
}

func testRecoveryCount(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	set := recoveryDigestsOf("a")
	dup := slices.Clone(set)
	dup[1] = dup[0]

	mustReplace(t, s, id, set, "recovery:replace-ok")

	for name, ds := range map[string][]mfa.Digest{
		"none":       nil,
		"too few":    set[:mfa.RecoveryCodeCount-1],
		"too many":   append(slices.Clone(set), mfa.DigestOf([]byte("extra"))),
		"duplicates": dup,
	} {
		object := "recovery:replace-bad-" + strings.ReplaceAll(name, " ", "-")

		err := s.ReplaceRecoveryCodes(
			t.Context(),
			id,
			ds,
			entry(object, at(11)),
			denialEntry(object, at(11)),
		)
		if !errors.Is(err, mfa.ErrInvalid) {
			t.Fatalf("replace with %s: err = %v, want ErrInvalid", name, err)
		}

		wantOneDenial(t, s, object)
		wantLeft(t, s, id, mfa.RecoveryCodeCount)
	}

	_, useErr := s.UseRecoveryCode(
		t.Context(),
		id,
		set[0],
		entry("recovery:use-kept", at(12)),
		denialEntry("recovery:use-kept", at(12)),
	)
	if useErr != nil {
		t.Fatalf("use of a code of the kept set: %v", useErr)
	}
}

func testRecoveryUseOnce(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	set := recoveryDigestsOf("a")
	mustReplace(t, s, id, set, "recovery:replace")

	left, err := s.UseRecoveryCode(
		t.Context(),
		id,
		set[3],
		entry("recovery:use-1", at(11)),
		denialEntry("recovery:use-1", at(11)),
	)
	if err != nil || left != mfa.RecoveryCodeCount-1 {
		t.Fatalf("first use = %d, %v; want %d, nil", left, err, mfa.RecoveryCodeCount-1)
	}

	_, err = s.UseRecoveryCode(
		t.Context(),
		id,
		set[3],
		entry("recovery:use-2", at(12)),
		denialEntry("recovery:use-2", at(12)),
	)

	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("second use: err = %v, want ErrNotFound", err)
	}

	wantLeft(t, s, id, mfa.RecoveryCodeCount-1)

	if got := entries(t, s, "recovery:use-1"); len(got) != 1 {
		t.Fatalf("entries of the first use = %d, want 1", len(got))
	}

	wantOneDenial(t, s, "recovery:use-2")

	// The store keeps and compares the digest it gets: one changed bit finds nothing.
	_, err = s.UseRecoveryCode(
		t.Context(),
		id,
		flipped(set[4]),
		entry("recovery:use-3", at(13)),
		denialEntry("recovery:use-3", at(13)),
	)

	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("use of a changed digest: err = %v, want ErrNotFound", err)
	}

	wantOneDenial(t, s, "recovery:use-3")
}

func testRecoveryOtherPerson(t *testing.T, s Store) {
	t.Helper()

	id, other := personID(t, s), secondPerson(t, s)
	set := recoveryDigestsOf("a")
	mustReplace(t, s, id, set, "recovery:replace")

	_, err := s.UseRecoveryCode(
		t.Context(),
		other,
		set[0],
		entry("recovery:use-other", at(11)),
		denialEntry("recovery:use-other", at(11)),
	)

	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("use of a code of another person: err = %v, want ErrNotFound", err)
	}

	wantOneDenial(t, s, "recovery:use-other")

	wantLeft(t, s, id, mfa.RecoveryCodeCount)
	wantLeft(t, s, other, 0)
}

func testRecoveryConcurrent(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	set := recoveryDigestsOf("a")
	mustReplace(t, s, id, set, "recovery:replace")

	const callers = 8

	var (
		wg   sync.WaitGroup
		wins atomic.Int32
	)

	for i := range callers {
		wg.Go(func() {
			object := "recovery:use-" + strconv.Itoa(i)
			_, err := s.UseRecoveryCode(
				t.Context(),
				id,
				set[0],
				entry(object, at(11)),
				denialEntry(object, at(11)),
			)

			switch {
			case err == nil:
				wins.Add(1)
			case !errors.Is(err, mfa.ErrNotFound):
				t.Errorf("concurrent use: err = %v, want nil or ErrNotFound", err)
			default:
				// The other result is the expected loss.
			}
		})
	}

	wg.Wait()

	if wins.Load() != 1 {
		t.Fatalf("concurrent uses of one code: %d wins, want 1", wins.Load())
	}

	wantLeft(t, s, id, mfa.RecoveryCodeCount-1)
}

func testPendingReadBack(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	want := pendingOf(1, id)
	d := mustCreatePending(t, s, 1, id)

	got, err := s.PendingByDigest(t.Context(), d, at(1))
	if err != nil {
		t.Fatalf("pending by digest: %v", err)
	}

	if !samePending(got, want) {
		t.Fatalf("pending = %+v, want %+v", got, want)
	}

	err = createPending(t, s, pendingOf(2, id), d, "pending:create-in-use")
	if !errors.Is(err, mfa.ErrAlreadyExists) {
		t.Fatalf("create with a digest in use: err = %v, want ErrAlreadyExists", err)
	}

	wantOneDenial(t, s, "pending:create-in-use")

	if _, err := s.PendingByDigest(t.Context(), flipped(d), at(1)); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("pending by a changed digest: err = %v, want ErrNotFound", err)
	}

	bad := pendingOf(3, id)
	bad.Method = "telepathy"

	if err := createPending(t, s, bad, pendingDigest(3), "pending:create-bad"); !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("create with a method that is not allowed: err = %v, want ErrInvalid", err)
	}

	// Pending.Validate is the one refusal with no entry.
	if got := entries(t, s, "pending:create-bad"); len(got) != 0 {
		t.Fatalf("entries of the invalid create = %d, want 0", len(got))
	}
}

// samePending reports whether got is the pending sign-in want with no failure.
func samePending(got, want mfa.Pending) bool {
	return got.ID == want.ID && got.PersonID == want.PersonID && got.Method == want.Method &&
		got.SourceIP == want.SourceIP && got.UserAgent == want.UserAgent && got.Failures == 0 &&
		got.EnrollsOnly == want.EnrollsOnly && got.CreatedAt.Equal(want.CreatedAt) &&
		got.ExpiresAt.Equal(want.ExpiresAt) && got.FirstAt.Equal(want.FirstAt)
}

func testPendingExpiry(t *testing.T, s Store) {
	t.Helper()

	d := mustCreatePending(t, s, 1, personID(t, s))
	life := int(mfa.PendingLifetime / time.Second)

	wantPending(t, s, d, life-1)

	if _, err := s.PendingByDigest(t.Context(), d, at(life)); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("pending at its expiry: err = %v, want ErrNotFound", err)
	}

	_, err := s.FailPending(t.Context(), d, at(life), denialEntry("pending:fail-expired", at(life)))
	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("fail after the expiry: err = %v, want ErrNotFound", err)
	}
}

func testPendingFailures(t *testing.T, s Store) {
	t.Helper()

	d := mustCreatePending(t, s, 1, personID(t, s))

	for i := 1; i <= mfa.PendingMaxFailures; i++ {
		n, err := s.FailPending(t.Context(), d, at(1), denialEntry("pending:fail", at(1)))
		if err != nil || n != i {
			t.Fatalf("failure %d = %d, %v; want %d, nil", i, n, err, i)
		}

		if i < mfa.PendingMaxFailures {
			wantPending(t, s, d, 1)
		}
	}

	if _, err := s.PendingByDigest(t.Context(), d, at(1)); !errors.Is(err, mfa.ErrVoid) {
		t.Fatalf("pending at the failure limit: err = %v, want ErrVoid", err)
	}
}

func testPendingVoid(t *testing.T, s Store) {
	t.Helper()

	d := mustCreatePending(t, s, 1, personID(t, s))

	for range mfa.PendingMaxFailures {
		if _, err := s.FailPending(t.Context(), d, at(1), denialEntry("pending:fail", at(1))); err != nil {
			t.Fatalf("fail: %v", err)
		}
	}

	for range 2 {
		n, err := s.FailPending(t.Context(), d, at(1), denialEntry("pending:fail", at(1)))
		if !errors.Is(err, mfa.ErrVoid) || n != 0 {
			t.Fatalf("fail of a void pending sign-in = %d, %v; want 0, ErrVoid", n, err)
		}
	}
}

func testPendingFailDenial(t *testing.T, s Store) {
	t.Helper()

	d := mustCreatePending(t, s, 1, personID(t, s))

	// A counted failure is a wrong factor: one denied entry.
	_, err := s.FailPending(t.Context(), d, at(1), denialEntry("pending:fail-counted", at(1)))
	if err != nil {
		t.Fatalf("counted fail: %v", err)
	}

	wantOneDenial(t, s, "pending:fail-counted")

	// A pending sign-in that is not there: one denied entry.
	_, err = s.FailPending(t.Context(), pendingDigest(99), at(1), denialEntry("pending:fail-gone", at(1)))
	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("fail of a pending sign-in that is not there: err = %v, want ErrNotFound", err)
	}

	wantOneDenial(t, s, "pending:fail-gone")

	// A void pending sign-in: one denied entry, and no new count.
	for range mfa.PendingMaxFailures - 1 {
		if _, err = s.FailPending(t.Context(), d, at(1), denialEntry("pending:fail-more", at(1))); err != nil {
			t.Fatalf("fail: %v", err)
		}
	}

	_, err = s.FailPending(t.Context(), d, at(1), denialEntry("pending:fail-void", at(1)))
	if !errors.Is(err, mfa.ErrVoid) {
		t.Fatalf("fail of a void pending sign-in: err = %v, want ErrVoid", err)
	}

	wantOneDenial(t, s, "pending:fail-void")

	// An entry that fails its check is refused before any write.
	bad := denialEntry("pending:fail-bad", at(1))
	bad.Action = ""

	if _, err = s.FailPending(t.Context(), d, at(1), bad); !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("fail with an invalid entry: err = %v, want audit.ErrInvalidEntry", err)
	}
}

func testPendingConcurrentFailures(t *testing.T, s Store) {
	t.Helper()

	d := mustCreatePending(t, s, 1, personID(t, s))

	const callers = 20

	var (
		wg     sync.WaitGroup
		passed atomic.Int32
	)

	for range callers {
		wg.Go(func() {
			_, err := s.FailPending(t.Context(), d, at(1), denialEntry("pending:fail", at(1)))

			switch {
			case err == nil:
				passed.Add(1)
			case !errors.Is(err, mfa.ErrVoid):
				t.Errorf("concurrent fail: err = %v, want nil or ErrVoid", err)
			default:
				// The other result is the expected loss.
			}
		})
	}

	wg.Wait()

	if passed.Load() != mfa.PendingMaxFailures {
		t.Fatalf("concurrent failures that passed = %d, want %d", passed.Load(), mfa.PendingMaxFailures)
	}
}

func testPendingComplete(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	d := mustCreatePending(t, s, 1, id)

	p, err := completePending(t, s, d, completionOf(t, 1, id, "pending:complete"), "pending:complete")
	if err != nil || p.ID != pendingOf(1, id).ID {
		t.Fatalf("complete = %+v, %v; want the pending sign-in psi-1, nil", p, err)
	}

	if _, byErr := s.PendingByDigest(t.Context(), d, at(2)); !errors.Is(byErr, mfa.ErrNotFound) {
		t.Fatalf("pending after the complete: err = %v, want ErrNotFound", byErr)
	}

	got, err := s.GetSession(t.Context(), "ses-1")
	if err != nil || got.PrincipalID != id {
		t.Fatalf("session after the complete = %+v, %v; want a session of %s", got, err, id)
	}

	if got := entries(t, s, "pending:complete"); len(got) != 1 {
		t.Fatalf("entries of the complete = %d, want 1", len(got))
	}
}

func testPendingSecondComplete(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	d := mustCreatePending(t, s, 1, id)

	_, firstErr := completePending(t, s, d, completionOf(t, 1, id, "pending:complete-1"), "pending:complete-1")
	if firstErr != nil {
		t.Fatalf("first complete: %v", firstErr)
	}

	_, err := completePending(t, s, d, completionOf(t, 2, id, "pending:complete-2"), "pending:complete-2")

	if !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("second complete: err = %v, want ErrNotFound", err)
	}

	if _, err := s.GetSession(t.Context(), "ses-2"); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("session of the second complete: err = %v, want ErrNotFound", err)
	}

	wantOneDenial(t, s, "pending:complete-2")
}

func testPendingSessionWriteFails(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	first := mustCreatePending(t, s, 1, id)
	second := mustCreatePending(t, s, 2, id)

	_, chkErr := completePending(t, s, first, completionOf(t, 1, id, "pending:complete-1"), "pending:complete-1")

	if chkErr != nil {
		t.Fatalf("first complete: %v", chkErr)
	}

	// The session ID ses-1 is in use, so the session write fails.
	_, err := completePending(t, s, second, completionOf(t, 1, id, "pending:complete-2"), "pending:complete-2")
	if !errors.Is(err, session.ErrAlreadyExists) {
		t.Fatalf("complete with a session ID in use: err = %v, want session.ErrAlreadyExists", err)
	}

	wantPending(t, s, second, 2)
	wantOneDenial(t, s, "pending:complete-2")
}

func testPendingOtherPersonSession(t *testing.T, s Store) {
	t.Helper()

	id, other := personID(t, s), secondPerson(t, s)
	d := mustCreatePending(t, s, 1, id)

	_, err := completePending(t, s, d, completionOf(t, 1, other, "pending:complete"), "pending:complete")

	if !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("complete with a session of another person: err = %v, want ErrInvalid", err)
	}

	wantPending(t, s, d, 2)
	wantOneDenial(t, s, "pending:complete")

	if _, err := s.GetSession(t.Context(), "ses-1"); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("session after the refusal: err = %v, want ErrNotFound", err)
	}
}

func testPendingPersonDeleted(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	d := mustCreatePending(t, s, 1, id)

	if err := s.DeletePrincipal(t.Context(), id, entry(principal.Ref(id), at(2))); err != nil {
		t.Fatalf("delete the person: %v", err)
	}

	_, err := completePending(
		t, s, d, completionOf(t, 1, id, "pending:complete-deleted"), "pending:complete-deleted",
	)

	if !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("complete for a deleted person: err = %v, want ErrInvalid", err)
	}

	wantPending(t, s, d, 2)

	if _, err := s.GetSession(t.Context(), "ses-1"); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("session after the refusal: err = %v, want ErrNotFound", err)
	}

	wantOneDenial(t, s, "pending:complete-deleted")
}

func testPendingSessionChecks(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	d := mustCreatePending(t, s, 1, id)

	// A session that CreateSession refuses is refused here too, and the
	// pending sign-in stays.
	bad := sessionOf(1, id)
	bad.ID = "not-a-session-id"

	_, err := completePending(
		t,
		s,
		d,
		completionWith(t, bad, sessionDigest("x"), entry("pending:complete-bad", at(2))),
		"pending:complete-bad",
	)

	if !errors.Is(err, session.ErrInvalid) {
		t.Fatalf("complete with an invalid session: err = %v, want session.ErrInvalid", err)
	}

	wantPending(t, s, d, 2)
	wantOneDenial(t, s, "pending:complete-bad")

	if disErr := s.DisablePrincipal(t.Context(), id, entry(principal.Ref(id), at(1))); disErr != nil {
		t.Fatalf("disable the person: %v", disErr)
	}

	_, err = completePending(
		t, s, d, completionOf(t, 2, id, "pending:complete-disabled"), "pending:complete-disabled",
	)

	if !errors.Is(err, session.ErrPrincipalDisabled) {
		t.Fatalf("complete for a disabled person: err = %v, want session.ErrPrincipalDisabled", err)
	}

	wantPending(t, s, d, 2)
	wantOneDenial(t, s, "pending:complete-disabled")

	if enErr := s.EnablePrincipal(t.Context(), id, entry(principal.Ref(id), at(3))); enErr != nil {
		t.Fatalf("enable the person: %v", enErr)
	}

	_, goodErr := completePending(t, s, d, completionOf(t, 3, id, "pending:complete-good"), "pending:complete-good")

	if goodErr != nil {
		t.Fatalf("complete after the enable: %v", goodErr)
	}

	got, err := s.GetSession(t.Context(), "ses-3")
	if err != nil || got.ID != "ses-3" || got.PrincipalID != id || !got.CreatedAt.Equal(at(1)) {
		t.Fatalf("session read back = %+v, %v; want ses-3 of %s", got, err, id)
	}
}

func testPendingCompleteVoid(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	d := mustCreatePending(t, s, 1, id)

	for range mfa.PendingMaxFailures {
		if _, err := s.FailPending(t.Context(), d, at(1), denialEntry("pending:fail", at(1))); err != nil {
			t.Fatalf("fail: %v", err)
		}
	}

	_, err := completePending(t, s, d, completionOf(t, 1, id, "pending:complete"), "pending:complete")

	if !errors.Is(err, mfa.ErrVoid) {
		t.Fatalf("complete of a void pending sign-in: err = %v, want ErrVoid", err)
	}

	wantOneDenial(t, s, "pending:complete")

	if _, err := s.GetSession(t.Context(), "ses-1"); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("session after the refusal: err = %v, want ErrNotFound", err)
	}
}

func testPendingConcurrentComplete(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	d := mustCreatePending(t, s, 1, id)

	const callers = 6

	var (
		wg   sync.WaitGroup
		wins atomic.Int32
	)

	for i := range callers {
		c := completionOf(t, i+1, id, "pending:complete-"+strconv.Itoa(i))

		wg.Go(func() {
			object := "pending:complete-" + strconv.Itoa(i)

			_, err := completePending(t, s, d, c, object)

			switch {
			case err == nil:
				wins.Add(1)
			case !errors.Is(err, mfa.ErrNotFound):
				t.Errorf("concurrent complete: err = %v, want nil or ErrNotFound", err)
			default:
				// The other result is the expected loss.
			}
		})
	}

	wg.Wait()

	if wins.Load() != 1 {
		t.Fatalf("concurrent completes: %d wins, want 1", wins.Load())
	}

	made := 0

	for i := range callers {
		if _, err := s.GetSession(t.Context(), "ses-"+strconv.Itoa(i+1)); err == nil {
			made++
		}
	}

	if made != 1 {
		t.Fatalf("sessions after the concurrent completes = %d, want 1", made)
	}
}

func testPendingPrune(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	life := int(mfa.PendingLifetime / time.Second)

	early := pendingOf(1, id)
	late := pendingOf(2, id)
	late.CreatedAt, late.FirstAt = at(100), at(100)
	late.ExpiresAt = at(100).Add(mfa.PendingLifetime)

	if err := createPending(t, s, early, pendingDigest(1), "pending:create-early"); err != nil {
		t.Fatalf("create early: %v", err)
	}

	if err := createPending(t, s, late, pendingDigest(2), "pending:create-late"); err != nil {
		t.Fatalf("create late: %v", err)
	}

	if n, err := s.PrunePending(t.Context(), at(life-1)); err != nil || n != 0 {
		t.Fatalf("prune before any expiry = %d, %v; want 0, nil", n, err)
	}

	if n, err := s.PrunePending(t.Context(), at(life)); err != nil || n != 1 {
		t.Fatalf("prune at the first expiry = %d, %v; want 1, nil", n, err)
	}

	wantPending(t, s, pendingDigest(2), life)

	if n, err := s.PrunePending(t.Context(), at(life)); err != nil || n != 0 {
		t.Fatalf("second prune = %d, %v; want 0, nil", n, err)
	}
}

func testScopeRefused(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	set := recoveryDigestsOf("a")
	mustReplace(t, s, id, set, "recovery:replace")
	d := mustCreatePending(t, s, 1, id)

	err := s.ReplaceRecoveryCodes(
		t.Context(),
		id,
		recoveryDigestsOf("b"),
		otherScope("recovery:replace-scope", at(11)),
		denialEntry("recovery:replace-scope", at(11)),
	)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("replace with an entry of another scope: err = %v, want audit.ErrInvalidEntry", err)
	}

	_, err = s.UseRecoveryCode(
		t.Context(),
		id,
		set[0],
		otherScope("recovery:use-scope", at(12)),
		denialEntry("recovery:use-scope", at(12)),
	)

	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("use with an entry of another scope: err = %v, want audit.ErrInvalidEntry", err)
	}

	scoped := entry("pending:complete-scope", at(2))
	scoped.Namespace = "team"

	// The denial entry of another scope is refused as well when the success
	// entry is good: the check of the denial entry must not hide behind the
	// check of the success entry.
	err = s.ReplaceRecoveryCodes(
		t.Context(),
		id,
		recoveryDigestsOf("c"),
		entry("recovery:replace-denial-scope", at(11)),
		otherScope("recovery:replace-denial-scope", at(11)),
	)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("replace with a denial entry of another scope: err = %v, want audit.ErrInvalidEntry", err)
	}

	_, err = s.UseRecoveryCode(
		t.Context(),
		id,
		set[1],
		entry("recovery:use-denial-scope", at(12)),
		otherScope("recovery:use-denial-scope", at(12)),
	)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("use with a denial entry of another scope: err = %v, want audit.ErrInvalidEntry", err)
	}

	_, err = completePending(
		t, s, d, completionWith(t, sessionOf(2, id), sessionDigest("y"), scoped), "pending:complete-scope",
	)

	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("complete with an entry of another scope: err = %v, want audit.ErrInvalidEntry", err)
	}

	// The denial entry of another scope is refused as well, with a good
	// completion.
	_, err = s.CompletePending(
		t.Context(),
		d,
		at(2),
		completionOf(t, 3, id, "pending:complete-denial-scope"),
		otherScope("pending:complete-denial-scope", at(2)),
	)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("complete with a denial entry of another scope: err = %v, want audit.ErrInvalidEntry", err)
	}

	err = s.CreatePending(
		t.Context(), pendingOf(5, id), pendingDigest(5), otherScope("pending:create-denial-scope", at(2)),
	)
	if !errors.Is(err, audit.ErrInvalidEntry) {
		t.Fatalf("create with a denial entry of another scope: err = %v, want audit.ErrInvalidEntry", err)
	}

	if _, byErr := s.PendingByDigest(t.Context(), pendingDigest(5), at(2)); !errors.Is(byErr, mfa.ErrNotFound) {
		t.Fatalf("pending after the refused create: err = %v, want ErrNotFound", byErr)
	}

	wantPending(t, s, d, 2)
	wantLeft(t, s, id, mfa.RecoveryCodeCount)

	for _, object := range []string{
		"recovery:replace-scope", "recovery:use-scope", "pending:complete-scope",
		"recovery:replace-denial-scope", "recovery:use-denial-scope",
		"pending:complete-denial-scope", "pending:create-denial-scope",
	} {
		if got := entries(t, s, object); len(got) != 0 {
			t.Fatalf("entries about %s = %d, want 0", object, len(got))
		}
	}
}

func testDigestOnly(t *testing.T, s Store) {
	t.Helper()

	id := personID(t, s)
	secret := []byte("pending-secret-0")
	d := mfa.DigestOf(secret)

	if err := createPending(t, s, pendingOf(0, id), d, "pending:create-digest"); err != nil {
		t.Fatalf("create pending: %v", err)
	}

	// The caller gives a digest, and the store keys by the whole digest. The
	// secret as bytes of a digest, the digest of the digest and a digest with
	// a changed last byte find nothing.
	var asDigest mfa.Digest

	copy(asDigest[:], secret)

	lastByte := d
	lastByte[len(lastByte)-1] ^= 1

	for name, key := range map[string]mfa.Digest{
		"secret": asDigest, "digest of the digest": mfa.DigestOf(d[:]), "changed last byte": lastByte,
	} {
		if _, err := s.PendingByDigest(t.Context(), key, at(1)); !errors.Is(err, mfa.ErrNotFound) {
			t.Fatalf("pending by the %s: err = %v, want ErrNotFound", name, err)
		}
	}

	wantPending(t, s, d, 1)
}

// sessionDigest returns the digest that keys a session, from a label.
func sessionDigest(label string) session.Digest {
	return sha256.Sum256([]byte("session-secret-" + label))
}
