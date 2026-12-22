package stepuptest

import (
	"strconv"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
)

// FailAppender is an optional interface of a store under test. FailAppendOf
// makes the next append of an audit entry about object fail. A store that does
// not implement it skips the case of the failed append.
type FailAppender interface {
	FailAppendOf(object string)
}

// badIDs are the pairs of a person ID and a factor ID where at least one is not
// valid.
func badIDs(person, factor string) [][2]string {
	return [][2]string{
		{badPerson, factor},
		{"", factor},
		{slashBad, factor},
		{person, badFactor},
		{person, ""},
	}
}

func testEnrollNoPerson(t *testing.T, s TOTPStore) {
	t.Helper()
	e := serverEntry("totp:enroll-no-person", totpAt(entrySecond))
	err := s.EnrollTOTP(
		t.Context(),
		newPending("prn-missing", factorOne, []byte{1}),
		serverSuccessEntry(e.Object, e.At),
		e,
	)
	wantErr(t, "enroll for a person that does not exist", err, stepup.ErrInvalid)
	countAbout(t, s, e.Object, 1)
	wantErr(t, "factor of the missing person", errOf(s.TOTP(t.Context(), "prn-missing")), stepup.ErrNotFound)
}

func testBeginBadID(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	for _, bad := range []string{badPerson, "", slashBad} {
		e := f.entry("attempt")
		l := f.entry("lockout")
		_, err := s.BeginTOTPAttempt(t.Context(), bad, at, e, l)
		wantErr(t, "attempt of person "+bad, err, stepup.ErrInvalid)
		countAbout(t, s, e.Object, 1)
		countAbout(t, s, l.Object, 0)
	}
	f.wantState(0, 0, stateActive)
}

func testSignInBadID(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	for _, c := range badIDs(personOne, factorOne) {
		e := f.entry("signin")
		err := s.AcceptSignInStep(t.Context(), stepup.TOTPRef{PersonID: c[0], ID: c[1]}, firstStep, at, e)
		wantErr(t, "sign-in step with "+c[0]+"/"+c[1], err, stepup.ErrInvalid)
		countAbout(t, s, e.Object, 1)
	}
	f.wantState(0, 0, stateActive)
}

func testFailBadID(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	for _, c := range badIDs(personOne, factorOne) {
		for range stepup.TOTPSignInMaxFailures {
			r := f.entry("signin-refusal")
			l := f.entry("signin-lockout")
			err := s.FailSignInStep(t.Context(), stepup.TOTPRef{PersonID: c[0], ID: c[1]}, at, r, l)
			wantErr(t, "failed check with "+c[0]+"/"+c[1], err, stepup.ErrInvalid)
			countAbout(t, s, r.Object, 1)
			countAbout(t, s, l.Object, 0)
		}
	}
	f.mustSignIn(firstStep, at)
}

func testAcceptForeignRefusal(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	a := f.mustBegin(at)
	e := foreign(f.entry("refusal"))
	wantErr(
		t,
		"accept with a refusal entry of another scope",
		s.AcceptStep(t.Context(), a, firstStep, at, e),
		audit.ErrInvalidEntry,
	)
	wantNoEntries(t, s, e.Object)
	// The reservation is not consumed.
	f.mustAccept(a, firstStep)
}

func testResetBadID(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	for _, bad := range []string{badPerson, "", slashBad} {
		e := f.entry("reset")
		wantErr(
			t,
			"reset of person "+bad,
			s.ResetTOTP(t.Context(), bad, f.successEntry("reset"), e),
			stepup.ErrInvalid,
		)
		countAbout(t, s, e.Object, 1)
	}
	f.wantState(0, 0, stateActive)
	if got := f.factorNow(); got.ID != factorOne {
		t.Fatalf("factor after a refused reset = %s, want tot-1", got.ID)
	}
}

func testAcceptChangedCopy(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	live := f.mustBegin(at)
	changes := []func(a *stepup.Attempt){
		func(a *stepup.Attempt) { a.Count++ },
		func(a *stepup.Attempt) { a.Count-- },
		func(a *stepup.Attempt) { a.At = a.At.Add(1) },
		func(a *stepup.Attempt) { a.ExpiresAt = a.ExpiresAt.Add(1) },
		func(a *stepup.Attempt) { a.TOTPID = factorOther },
	}
	for _, change := range changes {
		c := live
		change(&c)
		f.refuseAccept(c, firstStep, at, stepup.ErrNotFound)
	}
	// No changed copy consumed the reservation.
	f.mustAccept(live, firstStep)
}

func testSignInBadIDForeign(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	for _, c := range badIDs(personOne, factorOne) {
		e := foreign(f.entry("signin"))
		err := s.AcceptSignInStep(t.Context(), stepup.TOTPRef{PersonID: c[0], ID: c[1]}, firstStep, at, e)
		wantErr(t, "sign-in step with "+c[0]+"/"+c[1]+" and a foreign entry", err, audit.ErrInvalidEntry)
		wantNoEntries(t, s, e.Object)
	}
}

func testFailForeignEntry(t *testing.T, s TOTPStore) {
	t.Helper()
	at := totpAt(startSecond)
	for i, mutate := range []func(r, l *audit.Entry){
		func(r, _ *audit.Entry) { *r = foreign(*r) },
		func(_, l *audit.Entry) { *l = foreign(*l) },
	} {
		f := newFixture(t, s, "prn-p"+string(rune('1'+i)), "tot-"+string(rune('1'+i)))
		for range stepup.TOTPSignInMaxFailures {
			r := f.entry("signin-refusal")
			l := f.entry("signin-lockout")
			mutate(&r, &l)
			err := s.FailSignInStep(t.Context(), stepup.TOTPRef{PersonID: f.person, ID: f.factor}, at, r, l)
			wantErr(t, "failed check with an entry of another scope", err, audit.ErrInvalidEntry)
			wantNoEntries(t, s, r.Object, l.Object)
		}
		// Nothing counted: the sign-in is not locked.
		// Another time than the failed check: only the attempt that set a lock
		// passes it, so a lock that stayed fails here.
		f.mustSignIn(firstStep, at.Add(time.Millisecond))
	}
}

func testFailBadIDForeign(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	for _, c := range badIDs(personOne, factorOne) {
		r := foreign(f.entry("signin-refusal"))
		l := f.entry("signin-lockout")
		err := s.FailSignInStep(t.Context(), stepup.TOTPRef{PersonID: c[0], ID: c[1]}, at, r, l)
		wantErr(t, "failed check with "+c[0]+"/"+c[1]+" and a foreign entry", err, audit.ErrInvalidEntry)
		wantNoEntries(t, s, r.Object, l.Object)
	}
}

func testAcceptBadIDForeign(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	live := f.mustBegin(at)
	for _, c := range badIDs(personOne, factorOne) {
		a := live
		a.PersonID = c[0]
		a.TOTPID = c[1]
		e := foreign(f.entry("refusal"))
		wantErr(
			t,
			"accept with "+c[0]+"/"+c[1]+" and a foreign entry",
			s.AcceptStep(t.Context(), a, firstStep, at, e),
			audit.ErrInvalidEntry,
		)
		wantNoEntries(t, s, e.Object)
	}
	f.mustAccept(live, firstStep)
}

func testFailAppendFails(t *testing.T, s TOTPStore) {
	t.Helper()
	fa, ok := s.(FailAppender)
	if !ok {
		t.Skip("the store cannot make an append fail")
	}
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.failN(stepup.TOTPSignInMaxFailures-1, at)
	r := f.entry("signin-refusal")
	l := f.entry("signin-lockout")
	fa.FailAppendOf(l.Object)
	if err := s.FailSignInStep(t.Context(), stepup.TOTPRef{PersonID: f.person, ID: f.factor}, at, r, l); err == nil {
		t.Fatal("failed check with a failed lockout append passed, want an error")
	}
	wantNoEntries(t, s, l.Object, r.Object)
	// The count, the lock and the refusal entry rolled back: this step passes, and one more
	// failed check does not lock.
	// Another time than the failed check: only the attempt that set a lock
	// passes it, so a lock that stayed fails here.
	f.mustSignIn(firstStep, at.Add(time.Millisecond))
}

// testEnrollForeignEntries sends an entry of another scope to EnrollTOTP, once
// as the success entry and once as the refusal entry, each time with a good
// entry in the other place. Each call must fail before it writes.
func testEnrollForeignEntries(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(entrySecond)

	for i, c := range []struct {
		name    string
		foreign func(success, denial audit.Entry) (audit.Entry, audit.Entry)
	}{
		{"success entry", func(ok, denial audit.Entry) (audit.Entry, audit.Entry) { return foreign(ok), denial }},
		{"refusal entry", func(ok, denial audit.Entry) (audit.Entry, audit.Entry) { return ok, foreign(denial) }},
	} {
		object := "totp:enroll-foreign-" + strconv.Itoa(i)
		success, denial := c.foreign(serverSuccessEntry(object, at), serverEntry(object, at))
		err := s.EnrollTOTP(t.Context(), newPending(personOne, "tot-foreign", []byte{1}), success, denial)
		wantErr(t, "enroll with a "+c.name+" of another scope", err, audit.ErrInvalidEntry)
		wantNoEntries(t, s, object)
	}

	if got := f.factorNow(); got.ID != factorOne {
		t.Fatalf("factor after the refused enrolls = %s, want %s", got.ID, factorOne)
	}
}
