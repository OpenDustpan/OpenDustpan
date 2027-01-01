package mfatest

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// EnrollmentStore is every persistence port that the suite of RunEnrollment
// exercises.
type EnrollmentStore interface {
	mfa.EnrollmentCodeStore
	audit.Store
	principal.RecordStore
}

// EnrollmentFactory returns a fresh, empty store for one subtest of
// RunEnrollment.
type EnrollmentFactory func(t *testing.T) EnrollmentStore

type enrollmentCase struct {
	name string
	test func(t *testing.T, s EnrollmentStore)
}

func enrollmentCases() []enrollmentCase {
	return []enrollmentCase{
		{name: "an issued code reads back without its digest", test: testEnrollIssue},
		{name: "a new code ends the earlier one with one entry", test: testEnrollReplace},
		{name: "an issue that Validate refuses changes nothing and appends one denial entry", test: testEnrollInvalid},
		{name: "a taken ID or digest fails with ErrAlreadyExists and changes nothing", test: testEnrollTaken},
		{
			name: "an issue for a principal that is not a person, does not exist, is disabled or is a " +
				"break-glass account fails with ErrInvalid " +
				"and appends one denial entry",
			test: testEnrollNotPerson,
		},
		{name: "a code works once", test: testEnrollUseOnce},
		{name: "a wrong code and the code of another person fail with ErrNotFound", test: testEnrollWrong},
		{name: "the code of a person who is disabled later fails and stays", test: testEnrollUseDisabled},
		{name: "a code works before its end and not at its end", test: testEnrollExpiry},
		{name: "of many uses at the same time one wins", test: testEnrollConcurrentUse},
		{name: "of many issues at the same time one code stays", test: testEnrollConcurrentIssue},
		{name: "a revoke ends the code of the person only", test: testEnrollRevoke},
		{name: "a prune ends the expired codes only, with one entry for each", test: testEnrollPrune},
		{name: "a prune deletes no more than one batch", test: testEnrollPruneBatch},
		{name: "an entry of another scope is refused and changes nothing", test: testEnrollScope},
	}
}

// EnrollmentCaseNames returns the names of the cases of RunEnrollment, in the
// order of the run.
func EnrollmentCaseNames() []string {
	cases := enrollmentCases()
	names := make([]string, 0, len(cases))

	for _, c := range cases {
		names = append(names, c.name)
	}

	return names
}

// RunEnrollment runs every case of the EnrollmentCodeStore suite against the
// stores that newStore returns.
func RunEnrollment(t *testing.T, newStore EnrollmentFactory) {
	t.Helper()

	if newStore == nil {
		t.Fatal("mfatest.RunEnrollment needs a store factory")
	}

	for _, c := range enrollmentCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.test(t, newStore(t))
		})
	}
}

const (
	enrollAdmin  = "prn-admin"
	enrollPerson = "prn-person"
	enrollOther  = "prn-other"
)

// enrollPersons makes the administrator and two persons.
func enrollPersons(t *testing.T, s EnrollmentStore) {
	t.Helper()

	for i, id := range []string{enrollAdmin, enrollPerson, enrollOther} {
		mustPrincipal(t, s, principalOf(id, "person-"+strconv.Itoa(i), principal.KindPerson))
	}
}

// codeFor returns the valid code enc-<n> for the person person, issued at
// at(0) with the default life.
func codeFor(n int, person string) mfa.EnrollmentCode {
	return mfa.EnrollmentCode{
		CreatedAt: at(0),
		ExpiresAt: at(0).Add(mfa.DefaultEnrollmentCodeLife),
		ID:        "enc-" + strconv.Itoa(n),
		PersonID:  person,
		CreatedBy: enrollAdmin,
		Reason:    "new laptop",
	}
}

func enrollDigest(n int) mfa.Digest {
	return mfa.DigestOf([]byte("enrollment-code-" + strconv.Itoa(n)))
}

// endedEntry makes the entry of the end of a code. Its object names the code.
func endedEntry(old mfa.EnrollmentCode) audit.Entry {
	return entry("ended:"+old.ID, at(1))
}

func issueCode(t *testing.T, s EnrollmentStore, c mfa.EnrollmentCode, d mfa.Digest, object string) error {
	t.Helper()

	return s.IssueEnrollmentCode(t.Context(), c, d, endedEntry, &mfa.EnrollmentEntries{
		Success: entry(object, at(0)), Denial: denialEntry(object, at(0)),
	})
}

func mustIssue(t *testing.T, s EnrollmentStore, n int, person string) mfa.EnrollmentCode {
	t.Helper()

	c := codeFor(n, person)
	if err := issueCode(t, s, c, enrollDigest(n), "issue:"+c.ID); err != nil {
		t.Fatalf("issue %s for %s: %v", c.ID, person, err)
	}

	return c
}

// useCall is one use of a code in the suite.
type useCall struct {
	person string
	digest mfa.Digest
	when   time.Time
	object string
}

func useCode(t *testing.T, s EnrollmentStore, call useCall) error {
	t.Helper()

	return s.UseEnrollmentCode(t.Context(), call.person, call.digest, call.when, &mfa.EnrollmentEntries{
		Success: entry(call.object, call.when), Denial: denialEntry(call.object, call.when),
	})
}

// wantOneSuccess fails the test when the entries about object are not exactly
// one successful entry.
func wantOneSuccess(t *testing.T, s audit.Store, object string) {
	t.Helper()

	if got := entries(t, s, object); len(got) != 1 || got[0].Outcome != audit.OutcomeSuccess {
		t.Fatalf("entries about %s = %+v, want exactly one successful entry", object, got)
	}
}

func wantNoEntry(t *testing.T, s audit.Store, object string) {
	t.Helper()

	if got := entries(t, s, object); len(got) != 0 {
		t.Fatalf("entries about %s = %+v, want none", object, got)
	}
}

// wantCode fails the test when the code of the person is not want.
func wantCode(t *testing.T, s EnrollmentStore, want mfa.EnrollmentCode) {
	t.Helper()

	got, err := s.EnrollmentCodeOf(t.Context(), want.PersonID)
	if err != nil {
		t.Fatalf("code of %s: %v", want.PersonID, err)
	}

	if !got.CreatedAt.Equal(want.CreatedAt) || !got.ExpiresAt.Equal(want.ExpiresAt) {
		t.Fatalf("times of the code = %s to %s, want %s to %s",
			got.CreatedAt, got.ExpiresAt, want.CreatedAt, want.ExpiresAt)
	}

	got.CreatedAt, got.ExpiresAt = want.CreatedAt, want.ExpiresAt
	if got != want {
		t.Fatalf("code of %s = %+v, want %+v", want.PersonID, got, want)
	}
}

func wantNoCode(t *testing.T, s EnrollmentStore, person string) {
	t.Helper()

	if _, err := s.EnrollmentCodeOf(t.Context(), person); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("code of %s: err = %v, want ErrNotFound", person, err)
	}
}

func testEnrollIssue(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)
	wantNoCode(t, s, enrollPerson)
	wantCode(t, s, mustIssue(t, s, 1, enrollPerson))
	wantOneSuccess(t, s, "issue:enc-1")
	wantNoCode(t, s, enrollOther)
}

func testEnrollReplace(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)
	mustIssue(t, s, 1, enrollPerson)
	kept := mustIssue(t, s, 2, enrollOther)
	next := mustIssue(t, s, 3, enrollPerson)

	wantCode(t, s, next)
	wantCode(t, s, kept)
	wantOneSuccess(t, s, "ended:enc-1")
	wantNoEntry(t, s, "ended:enc-2")

	replacedErr := useCode(t, s, useCall{enrollPerson, enrollDigest(1), at(2), "use:old"})
	if !errors.Is(replacedErr, mfa.ErrNotFound) {
		t.Fatalf("use of the replaced code: err = %v, want ErrNotFound", replacedErr)
	}

	wantCode(t, s, next)
}

func testEnrollInvalid(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)

	first := mustIssue(t, s, 1, enrollPerson)

	for name, change := range map[string]func(c *mfa.EnrollmentCode){
		"own account":  func(c *mfa.EnrollmentCode) { c.CreatedBy = enrollPerson },
		"no issuer":    func(c *mfa.EnrollmentCode) { c.CreatedBy = "" },
		"no reason":    func(c *mfa.EnrollmentCode) { c.Reason = " " },
		"long reason":  func(c *mfa.EnrollmentCode) { c.Reason = strings.Repeat("a", mfa.MaxEnrollmentReason+1) },
		"line break":   func(c *mfa.EnrollmentCode) { c.Reason = "a\r\nb" },
		"other prefix": func(c *mfa.EnrollmentCode) { c.ID = "pky-9" },
		"short life": func(c *mfa.EnrollmentCode) {
			c.ExpiresAt = c.CreatedAt.Add(mfa.MinEnrollmentCodeLife - time.Millisecond)
		},
		"long life": func(c *mfa.EnrollmentCode) {
			c.ExpiresAt = c.CreatedAt.Add(mfa.MaxEnrollmentCodeLife + time.Millisecond)
		},
	} {
		c := codeFor(9, enrollPerson)
		change(&c)

		object := "invalid:" + name
		if err := issueCode(t, s, c, enrollDigest(9), object); !errors.Is(err, mfa.ErrInvalid) {
			t.Fatalf("issue with %s: err = %v, want ErrInvalid", name, err)
		}

		wantOneDenial(t, s, object)
		wantCode(t, s, first)
	}

	wantNoEntry(t, s, "ended:enc-1")
}

func testEnrollTaken(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)

	first := mustIssue(t, s, 1, enrollPerson)
	other := mustIssue(t, s, 2, enrollOther)

	for name, d := range map[string]struct {
		id     int
		digest int
	}{
		"ID":     {id: 1, digest: 9},
		"digest": {id: 9, digest: 1},
	} {
		object := "taken:" + name

		err := issueCode(t, s, codeFor(d.id, enrollOther), enrollDigest(d.digest), object)
		if !errors.Is(err, mfa.ErrAlreadyExists) {
			t.Fatalf("issue with a taken %s: err = %v, want ErrAlreadyExists", name, err)
		}

		wantNoEntry(t, s, object)
	}

	wantNoEntry(t, s, "ended:enc-2")
	wantCode(t, s, first)
	wantCode(t, s, other)
}

func testEnrollNotPerson(t *testing.T, s EnrollmentStore) {
	t.Helper()
	mustPrincipal(t, s, principalOf("prn-svc", "service-1", principal.KindService))
	mustPrincipal(t, s, principalOf("prn-agent", principal.AgentSubject, principal.KindAgent))

	glass := principalOf("prn-glass", "glass", principal.KindPerson)
	glass.BreakGlass = true
	mustPrincipal(t, s, glass)

	mustPrincipal(t, s, principalOf("prn-demo", principal.DemoSubject, principal.KindPerson))
	mustPrincipal(t, s, principalOf("prn-off", "off", principal.KindPerson))

	if err := s.DisablePrincipal(t.Context(), "prn-off", entry("off", at(0))); err != nil {
		t.Fatalf("disable: %v", err)
	}

	for i, id := range []string{"prn-glass", "prn-off", "prn-demo"} {
		object := "not-enrollable:" + id

		err := issueCode(t, s, codeFor(i, id), enrollDigest(i), object)
		if !errors.Is(err, mfa.ErrInvalid) {
			t.Fatalf("issue for %s = %v, want ErrInvalid", id, err)
		}

		wantOneDenial(t, s, object)
		wantNoCode(t, s, id)
	}

	for i, id := range []string{"prn-svc", "prn-agent", "prn-missing"} {
		object := "not-person:" + id
		wantPersonRefusal(t, "issue for "+id, issueCode(t, s, codeFor(i, id), enrollDigest(i), object), mfa.ErrInvalid)
		wantOneDenial(t, s, object)
		wantNoCode(t, s, id)
	}
}

func testEnrollUseDisabled(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)

	c := mustIssue(t, s, 1, enrollPerson)

	if err := s.DisablePrincipal(t.Context(), enrollPerson, entry("off", at(0))); err != nil {
		t.Fatalf("disable: %v", err)
	}

	if err := useCode(t, s, useCall{enrollPerson, enrollDigest(1), at(0), "use:off"}); !errors.Is(err, mfa.ErrInvalid) {
		t.Fatalf("use by a disabled person = %v, want ErrInvalid", err)
	}

	wantOneDenial(t, s, "use:off")
	wantCode(t, s, c)
}

func testEnrollUseOnce(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)
	mustIssue(t, s, 1, enrollPerson)

	if err := useCode(t, s, useCall{enrollPerson, enrollDigest(1), at(2), "use:first"}); err != nil {
		t.Fatalf("first use: %v", err)
	}

	wantOneSuccess(t, s, "use:first")
	wantNoCode(t, s, enrollPerson)

	secondErr := useCode(t, s, useCall{enrollPerson, enrollDigest(1), at(3), "use:second"})
	if !errors.Is(secondErr, mfa.ErrNotFound) {
		t.Fatalf("second use: err = %v, want ErrNotFound", secondErr)
	}

	wantOneDenial(t, s, "use:second")
}

func testEnrollWrong(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)

	c := mustIssue(t, s, 1, enrollPerson)
	other := mustIssue(t, s, 2, enrollOther)

	for name, d := range map[string]mfa.Digest{
		"a wrong code":                flipped(enrollDigest(1)),
		"the code of another person":  enrollDigest(2),
		"the digest of an empty code": mfa.DigestOf(nil),
	} {
		if err := useCode(t, s, useCall{enrollPerson, d, at(2), "wrong:" + name}); !errors.Is(err, mfa.ErrNotFound) {
			t.Fatalf("use of %s: err = %v, want ErrNotFound", name, err)
		}

		wantOneDenial(t, s, "wrong:"+name)
	}

	wantCode(t, s, c)
	wantCode(t, s, other)
}

func testEnrollExpiry(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)

	c := mustIssue(t, s, 1, enrollPerson)
	other := mustIssue(t, s, 2, enrollOther)

	endErr := useCode(t, s, useCall{enrollPerson, enrollDigest(1), c.ExpiresAt, "use:end"})
	if !errors.Is(endErr, mfa.ErrNotFound) {
		t.Fatalf("use at the end: err = %v, want ErrNotFound", endErr)
	}

	wantOneDenial(t, s, "use:end")
	// The prune records the end of the code, so the refused use keeps it.
	wantCode(t, s, c)

	last := other.ExpiresAt.Add(-time.Millisecond)
	if err := useCode(t, s, useCall{enrollOther, enrollDigest(2), last, "use:last"}); err != nil {
		t.Fatalf("use in the last millisecond: %v", err)
	}
}

func testEnrollConcurrentUse(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)
	mustIssue(t, s, 1, enrollPerson)

	var (
		wg   sync.WaitGroup
		wins atomic.Int64
	)

	const callers = 8

	for i := range callers {
		wg.Go(func() {
			err := useCode(t, s, useCall{enrollPerson, enrollDigest(1), at(2), "race:" + strconv.Itoa(i)})
			if err == nil {
				wins.Add(1)
			} else if !errors.Is(err, mfa.ErrNotFound) {
				t.Errorf("use %d: err = %v, want nil or ErrNotFound", i, err)
			}
		})
	}

	wg.Wait()

	if got := wins.Load(); got != 1 {
		t.Fatalf("%d uses won, want 1", got)
	}
}

func testEnrollConcurrentIssue(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)

	var wg sync.WaitGroup

	const callers = 6

	for i := range callers {
		wg.Go(func() {
			if err := issueCode(t, s, codeFor(i, enrollPerson), enrollDigest(i), "race:"+strconv.Itoa(i)); err != nil {
				t.Errorf("issue %d: %v", i, err)
			}
		})
	}

	wg.Wait()

	works := 0

	for i := range callers {
		if useCode(t, s, useCall{enrollPerson, enrollDigest(i), at(2), "after:" + strconv.Itoa(i)}) == nil {
			works++
		}
	}

	if works != 1 {
		t.Fatalf("%d codes work after the race, want 1", works)
	}
}

func testEnrollRevoke(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)

	c := mustIssue(t, s, 1, enrollPerson)
	other := mustIssue(t, s, 2, enrollOther)

	revoke := func(person, id, object string) error {
		return s.RevokeEnrollmentCode(t.Context(), person, id, &mfa.EnrollmentEntries{
			Success: entry(object, at(2)), Denial: denialEntry(object, at(2)),
		})
	}

	if err := revoke(enrollPerson, other.ID, "revoke:other"); !errors.Is(err, mfa.ErrNotFound) {
		t.Fatalf("revoke of the code of another person: err = %v, want ErrNotFound", err)
	}

	wantOneDenial(t, s, "revoke:other")
	wantCode(t, s, c)

	if err := revoke(enrollPerson, c.ID, "revoke:own"); err != nil {
		t.Fatalf("revoke: %v", err)
	}

	wantOneSuccess(t, s, "revoke:own")
	wantNoCode(t, s, enrollPerson)
	wantCode(t, s, other)

	revokedErr := useCode(t, s, useCall{enrollPerson, enrollDigest(1), at(3), "use:revoked"})
	if !errors.Is(revokedErr, mfa.ErrNotFound) {
		t.Fatalf("use of a revoked code: err = %v, want ErrNotFound", revokedErr)
	}
}

func testEnrollPrune(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)

	c := mustIssue(t, s, 1, enrollPerson)

	long := codeFor(2, enrollOther)
	long.ExpiresAt = long.CreatedAt.Add(mfa.MaxEnrollmentCodeLife)

	if err := issueCode(t, s, long, enrollDigest(2), "issue:long"); err != nil {
		t.Fatalf("issue the long code: %v", err)
	}

	for _, step := range []struct {
		at   time.Time
		want int64
	}{
		{at: c.ExpiresAt.Add(-time.Millisecond), want: 0},
		{at: c.ExpiresAt, want: 1},
		{at: c.ExpiresAt, want: 0},
	} {
		n, err := s.PruneEnrollmentCodes(t.Context(), step.at, endedEntry)
		if err != nil || n != step.want {
			t.Fatalf("prune at %s = %d, %v; want %d, nil", step.at, n, err, step.want)
		}
	}

	wantOneSuccess(t, s, "ended:enc-1")
	wantNoEntry(t, s, "ended:enc-2")
	wantNoCode(t, s, enrollPerson)
	wantCode(t, s, long)
}

func testEnrollPruneBatch(t *testing.T, s EnrollmentStore) {
	t.Helper()
	mustPrincipal(t, s, principalOf(enrollAdmin, "admin", principal.KindPerson))

	const extra = 3

	for i := range mfa.EnrollmentPruneBatch + extra {
		id := "prn-p" + strconv.Itoa(i)
		mustPrincipal(t, s, principalOf(id, "many-"+strconv.Itoa(i), principal.KindPerson))
		mustIssue(t, s, i, id)
	}

	end := at(0).Add(mfa.DefaultEnrollmentCodeLife)

	for _, want := range []int64{mfa.EnrollmentPruneBatch, extra, 0} {
		if n, err := s.PruneEnrollmentCodes(t.Context(), end, endedEntry); err != nil || n != want {
			t.Fatalf("prune = %d, %v; want %d, nil", n, err, want)
		}
	}
}

func testEnrollScope(t *testing.T, s EnrollmentStore) {
	t.Helper()
	enrollPersons(t, s)

	c := mustIssue(t, s, 1, enrollPerson)
	good, denied := entry("scope", at(2)), denialEntry("scope", at(2))
	foreign := otherScope("scope", at(2))
	foreignEnd := func(mfa.EnrollmentCode) audit.Entry { return foreign }

	for name, call := range map[string]func() error{
		"issue": func() error {
			return s.IssueEnrollmentCode(
				t.Context(), codeFor(3, enrollPerson), enrollDigest(3), endedEntry,
				&mfa.EnrollmentEntries{Success: foreign, Denial: denied},
			)
		},
		"issue, denial": func() error {
			return s.IssueEnrollmentCode(
				t.Context(), codeFor(3, enrollPerson), enrollDigest(3), endedEntry,
				&mfa.EnrollmentEntries{Success: good, Denial: foreign},
			)
		},
		"issue, end of the earlier code": func() error {
			return s.IssueEnrollmentCode(
				t.Context(), codeFor(3, enrollPerson), enrollDigest(3), foreignEnd,
				&mfa.EnrollmentEntries{Success: good, Denial: denied},
			)
		},
		"use": func() error {
			return s.UseEnrollmentCode(t.Context(), enrollPerson, enrollDigest(1), at(2), &mfa.EnrollmentEntries{
				Success: foreign, Denial: denied,
			})
		},
		"use, denial": func() error {
			return s.UseEnrollmentCode(t.Context(), enrollPerson, enrollDigest(1), at(2), &mfa.EnrollmentEntries{
				Success: good, Denial: foreign,
			})
		},
		"revoke": func() error {
			return s.RevokeEnrollmentCode(t.Context(), enrollPerson, c.ID, &mfa.EnrollmentEntries{
				Success: foreign, Denial: denied,
			})
		},
		"revoke, denial": func() error {
			return s.RevokeEnrollmentCode(t.Context(), enrollPerson, c.ID, &mfa.EnrollmentEntries{
				Success: good, Denial: foreign,
			})
		},
		"prune": func() error {
			_, err := s.PruneEnrollmentCodes(t.Context(), c.ExpiresAt, foreignEnd)

			return err
		},
	} {
		if err := call(); !errors.Is(err, audit.ErrInvalidEntry) {
			t.Fatalf("%s with an entry of another scope: err = %v, want audit.ErrInvalidEntry", name, err)
		}
	}

	wantCode(t, s, c)
	wantNoEntry(t, s, "scope")
}
