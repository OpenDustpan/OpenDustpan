package stepuptest

import (
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
)

func testSignInHigher(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	for _, step := range []int64{firstStep, firstStep + 5} {
		object, err := f.signIn(step, at)
		if err != nil {
			t.Fatalf("sign-in step %d: %v", step, err)
		}
		countAbout(t, s, object, 0)
		f.wantState(0, step, stateActive)
	}
}

func testSignInUsed(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.mustSignIn(firstStep, at)
	f.refuseSignIn(firstStep, at, stepup.ErrUsed)
	f.refuseSignIn(firstStep-1, at, stepup.ErrUsed)
	f.wantState(0, firstStep, stateActive)
}

// inactive names a person and a factor ID that is not active.
type inactive struct {
	person string
	factor string
}

// notActive makes the three states of a factor that is not active: a person
// with no factor, a person with only a pending factor and an ID that is not
// the active factor.
func notActive(t *testing.T, s TOTPStore) inactive {
	t.Helper()
	newPerson(t, s, "prn-none")
	newFixture(t, s, personTwo, factorTwo)
	g := new(totpFixture)
	g.t = t
	g.s = s
	g.person = "prn-p3"
	newPerson(t, s, g.person)
	g.enroll("tot-3", []byte{3})
	return inactive{person: g.person, factor: "tot-3"}
}

func testSignInNotActive(t *testing.T, s TOTPStore) {
	t.Helper()
	pending := notActive(t, s)
	at := totpAt(startSecond)
	for _, c := range [][2]string{
		{"prn-none", factorOne}, {pending.person, pending.factor}, {personTwo, factorOther},
	} {
		e := serverEntry("totp:signin-not-active-"+c[0]+c[1], totpAt(entrySecond))
		err := s.AcceptSignInStep(t.Context(), stepup.TOTPRef{PersonID: c[0], ID: c[1]}, firstStep, at, e)
		wantErr(t, "sign-in step on "+c[0]+"/"+c[1], err, stepup.ErrNotFound)
		countAbout(t, s, e.Object, 1)
	}
}

func testSignInFailNotActive(t *testing.T, s TOTPStore) {
	t.Helper()
	pending := notActive(t, s)
	at := totpAt(startSecond)
	for _, c := range [][2]string{
		{"prn-none", factorOne}, {pending.person, pending.factor}, {personTwo, factorOther},
	} {
		for i := range stepup.TOTPSignInMaxFailures {
			r := serverEntry("totp:fail-not-active-"+c[0]+c[1]+string(rune('a'+i)), totpAt(entrySecond))
			l := serverEntry("totp:fail-not-active-lockout-"+c[0]+c[1]+string(rune('a'+i)), totpAt(entrySecond))
			err := s.FailSignInStep(t.Context(), stepup.TOTPRef{PersonID: c[0], ID: c[1]}, at, r, l)
			wantErr(t, "failed check on "+c[0]+"/"+c[1], err, stepup.ErrNotFound)
			countAbout(t, s, r.Object, 1)
			countAbout(t, s, l.Object, 0)
		}
	}
	// A refused check does not count for the factor that is confirmed later.
	g := new(totpFixture)
	g.t = t
	g.s = s
	g.person = pending.person
	g.confirm(pending.factor)
	g.mustSignIn(firstStep, at)
}

func testSignInCountersStay(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.drive(fewAttempts, at)
	f.wantState(fewAttempts, 0, stateActive)
	f.mustSignIn(firstStep, at)
	f.wantState(fewAttempts, firstStep, stateActive)
	f.refuseSignIn(firstStep, at, stepup.ErrUsed)
	f.wantState(fewAttempts, firstStep, stateActive)
	f.failN(fewAttempts, at)
	f.wantState(fewAttempts, firstStep, stateActive)
}

func testSignInTwoAtOnce(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	errs := atOnce(racers, func(int) error {
		_, err := f.signIn(firstStep, at)
		return err
	})
	got := tally(errs, stepup.ErrUsed)
	if got.passed != 1 || got.refused != racers-1 || got.other != 0 {
		t.Fatalf(
			"sign-in steps at the same time = %d passed, %d ErrUsed, %d other; want 1, %d, 0",
			got.passed,
			got.refused,
			got.other,
			racers-1,
		)
	}
	f.wantState(0, firstStep, stateActive)
}

// lockSignIn makes the sign-in lock with the fifth failed check at the time
// at, and returns the object of the lockout entry.
func lockSignIn(t *testing.T, f *totpFixture, at time.Time) string {
	t.Helper()
	results := f.failN(stepup.TOTPSignInMaxFailures, at)
	for _, r := range results[:len(results)-1] {
		wantCountedFailEntries(t, f.s, r)
	}
	countAbout(t, f.s, results[len(results)-1].refusal, 1)
	return results[len(results)-1].lockout
}

func testSignInFifthLocks(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.failN(stepup.TOTPSignInMaxFailures-1, at)
	f.mustSignIn(firstStep, at)
	// The good code reset the count, so five new failures lock.
	lockout := lockSignIn(t, f, at)
	countAbout(t, s, lockout, 1)
	f.refuseSignIn(firstStep+1, at.Add(time.Millisecond), stepup.ErrLocked)
	f.wantState(0, firstStep, stateActive)
}

func testSignInOwnLock(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	lockSignIn(t, f, at)
	// The first attempt after the lock counts, and locks again at once. Its
	// own code still passes, and ends the lock and the count.
	after := at.Add(stepup.TOTPLockDuration)
	if r := f.fail(after); r.err != nil {
		t.Fatalf("count after the end of the lock: %v", r.err)
	}
	f.refuseSignIn(firstStep, after.Add(time.Millisecond), stepup.ErrLocked)
	f.mustSignIn(firstStep, after)
	for _, r := range f.failN(stepup.TOTPSignInMaxFailures-1, after.Add(time.Millisecond)) {
		wantCountedFailEntries(t, s, r)
	}
	f.mustSignIn(firstStep+1, after.Add(time.Millisecond))
}

func testSignInLockedGood(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	lockSignIn(t, f, at)
	f.refuseSignIn(firstStep, at.Add(time.Millisecond), stepup.ErrLocked)
	f.refuseSignIn(firstStep, at.Add(stepup.TOTPLockDuration/twice), stepup.ErrLocked)
	f.wantState(0, 0, stateActive)
}

func testSignInFailWhileLocked(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	lockout := lockSignIn(t, f, at)
	for range 3 {
		r := f.fail(at.Add(stepup.TOTPLockDuration / twice))
		wantErr(t, "failed check while locked", r.err, stepup.ErrLocked)
		countAbout(t, s, r.refusal, 1)
		countAbout(t, s, r.lockout, 0)
	}
	countAbout(t, s, lockout, 1)
	// A failed check in the lock does not lengthen the lock.
	f.mustSignIn(firstStep, at.Add(stepup.TOTPLockDuration))
}

func testSignInLockEnd(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	lockSignIn(t, f, at)
	f.refuseSignIn(firstStep, at.Add(stepup.TOTPLockDuration-time.Millisecond), stepup.ErrLocked)
	f.mustSignIn(firstStep, at.Add(stepup.TOTPLockDuration))
}

func testSignInSuccessResets(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	for round := range int64(fewAttempts) {
		for _, r := range f.failN(stepup.TOTPSignInMaxFailures-1, at) {
			wantCountedFailEntries(t, s, r)
		}
		f.mustSignIn(firstStep+round, at)
	}
	f.wantState(0, firstStep+twice, stateActive)
}

func testSignInIndependent(t *testing.T, s TOTPStore) {
	t.Helper()
	at := totpAt(startSecond)

	// A step-up lock does not block the sign-in, and does not change.
	f := newFixture(t, s, personOne, factorOne)
	f.drive(stepup.TOTPLockLimit, at)
	f.mustSignIn(firstStep, at)
	f.wantState(stepup.TOTPLockLimit, firstStep, stateLocked)

	// A sign-in lock does not stop an attempt of the step-up.
	g := newFixture(t, s, personTwo, factorTwo)
	lockSignIn(t, g, at)
	if a := g.mustBegin(at); a.Count != 1 {
		t.Fatalf("count of the attempt in a sign-in lock = %d, want 1", a.Count)
	}
	g.wantState(1, 0, stateActive)

	// An attempt of the step-up is no failed sign-in check.
	h := newFixture(t, s, "prn-p3", "tot-3")
	h.failN(stepup.TOTPSignInMaxFailures-1, at)
	h.drive(smallBatch, at)
	h.mustSignIn(firstStep, at)
}

func testSignInDisabled(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	_, at := f.drive(stepup.TOTPDisableLimit, totpAt(startSecond))
	f.refuseSignIn(firstStep, at, stepup.ErrDisabled)
	f.refuseSignIn(firstStep+1, at.Add(day), stepup.ErrDisabled)
	// A failed check does not need the disable to be off, and counts apart.
	if r := f.fail(at); r.err != nil {
		t.Fatalf("failed check on a disabled factor: %v", r.err)
	}
	f.wantState(stepup.TOTPDisableLimit, 0, stateDisabled)
}

func testSignInForeignEntry(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	e := foreign(f.entry("signin"))
	err := s.AcceptSignInStep(
		t.Context(), stepup.TOTPRef{PersonID: personOne, ID: factorOne}, firstStep, at, e,
	)
	wantErr(t, "sign-in step with an entry of another scope", err, audit.ErrInvalidEntry)
	wantNoEntries(t, s, e.Object)
	f.wantState(0, 0, stateActive)
	f.mustSignIn(firstStep, at)
}

func testAcceptStepNotFoundExpired(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	a := f.mustBegin(at)
	missing := a
	missing.ID = "tra-missing"
	f.refuseAccept(missing, firstStep, at, stepup.ErrNotFound)
	f.refuseAccept(a, firstStep, a.ExpiresAt, stepup.ErrExpired)
	f.wantState(1, 0, stateActive)
}

func testAcceptStepUsed(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	a := f.mustBegin(at)
	f.mustAccept(a, firstStep)
	f.refuseAccept(a, firstStep+1, at, stepup.ErrUsed)
	f.refuseAccept(f.mustBegin(at), firstStep, at, stepup.ErrUsed)
	f.wantState(1, firstStep, stateActive)
}

// wantCountedFailEntries expects that a failed check that counted and did
// not lock stored its refusal entry, because a wrong code is a denial, and
// no lockout entry.
func wantCountedFailEntries(t *testing.T, s audit.Store, r failed) {
	t.Helper()
	countAbout(t, s, r.refusal, 1)
	countAbout(t, s, r.lockout, 0)
}

func testSignInWrongCodeEntry(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	for _, r := range f.failN(stepup.TOTPSignInMaxFailures-1, at) {
		wantCountedFailEntries(t, s, r)
	}
	last := f.fail(at)
	if last.err != nil {
		t.Fatalf("failed check that locks: %v", last.err)
	}
	countAbout(t, s, last.refusal, 1)
	countAbout(t, s, last.lockout, 1)
}
