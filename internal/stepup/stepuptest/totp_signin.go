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
		f.wantState(totpState{failures: 0, lastStep: step, locked: false, disabled: false})
	}
}

func testSignInUsed(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.mustSignIn(firstStep, at)
	f.refuseSignIn(firstStep, at, stepup.ErrUsed)
	f.refuseSignIn(firstStep-1, at, stepup.ErrUsed)
	f.wantState(totpState{failures: 0, lastStep: firstStep, locked: false, disabled: false})
}

// notActive makes the three states of a factor that is not active: a person
// with no factor, a person with only a pending factor and an ID that is not
// the active factor.
func notActive(t *testing.T, s TOTPStore) inactiveFactor {
	t.Helper()
	newPerson(t, s, "prn-none")
	newFixture(t, s, personTwo, "tot-2")
	g := new(totpFixture)
	g.t = t
	g.s = s
	g.person = "prn-p3"
	newPerson(t, s, g.person)
	g.enroll("tot-3", []byte{3})
	return inactiveFactor{person: g.person, factor: "tot-3"}
}

// inactiveFactor names the person and the factor ID of a pending factor.
type inactiveFactor struct{ person, factor string }

func testSignInNotActive(t *testing.T, s TOTPStore) {
	t.Helper()
	inactive := notActive(t, s)
	pending, pendingFactor := inactive.person, inactive.factor
	at := totpAt(startSecond)
	for _, c := range [][2]string{{"prn-none", factorOne}, {pending, pendingFactor}, {personTwo, factorOther}} {
		e := serverEntry("totp:signin-not-active-"+c[0]+c[1], totpAt(entrySecond))
		err := s.AcceptSignInStep(t.Context(), c[0], c[1], firstStep, at, e)
		wantErr(t, "sign-in step on "+c[0]+"/"+c[1], err, stepup.ErrNotFound)
		countAbout(t, s, e.Object, 1)
	}
}

func testSignInFailNotActive(t *testing.T, s TOTPStore) {
	t.Helper()
	inactive := notActive(t, s)
	pending, pendingFactor := inactive.person, inactive.factor
	at := totpAt(startSecond)
	for _, c := range [][2]string{{"prn-none", factorOne}, {pending, pendingFactor}, {personTwo, factorOther}} {
		for i := range stepup.TOTPSignInMaxFailures {
			r := serverEntry("totp:fail-not-active-"+c[0]+c[1]+string(rune('a'+i)), totpAt(entrySecond))
			l := serverEntry("totp:fail-not-active-lockout-"+c[0]+c[1]+string(rune('a'+i)), totpAt(entrySecond))
			err := s.FailSignInStep(t.Context(), c[0], c[1], at, r, l)
			wantErr(t, "failed check on "+c[0]+"/"+c[1], err, stepup.ErrNotFound)
			countAbout(t, s, r.Object, 1)
			countAbout(t, s, l.Object, 0)
		}
	}
	// A refused check does not count for the factor that is confirmed later.
	g := new(totpFixture)
	g.t = t
	g.s = s
	g.person = pending
	g.confirm(pendingFactor)
	g.mustSignIn(firstStep, at)
}

func testSignInCountersStay(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.drive(fewAttempts, at)
	f.wantState(totpState{failures: fewAttempts, lastStep: 0, locked: false, disabled: false})
	f.mustSignIn(firstStep, at)
	f.wantState(totpState{failures: fewAttempts, lastStep: firstStep, locked: false, disabled: false})
	f.refuseSignIn(firstStep, at, stepup.ErrUsed)
	f.wantState(totpState{failures: fewAttempts, lastStep: firstStep, locked: false, disabled: false})
	f.failN(fewAttempts, at)
	f.wantState(totpState{failures: fewAttempts, lastStep: firstStep, locked: false, disabled: false})
}

func testSignInTwoAtOnce(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	errs := atOnce(racers, func(int) error {
		_, err := f.signIn(firstStep, at)
		return err
	})
	if c := tally(errs, stepup.ErrUsed); c.passed != 1 || c.refused != racers-1 || c.other != 0 {
		t.Fatalf(
			"sign-in steps at the same time = %d passed, %d ErrUsed, %d other; want 1, %d, 0",
			c.passed,
			c.refused,
			c.other,
			racers-1,
		)
	}
	f.wantState(totpState{failures: 0, lastStep: firstStep, locked: false, disabled: false})
}

// lockSignIn makes the sign-in lock with the fifth failed check at the time
// at, and returns the object of the lockout entry.
func lockSignIn(t *testing.T, f *totpFixture, at time.Time) string {
	t.Helper()
	results := f.failN(stepup.TOTPSignInMaxFailures, at)
	for _, r := range results[:len(results)-1] {
		wantNoEntries(t, f.s, r.refusal, r.lockout)
	}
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
	f.refuseSignIn(firstStep+1, at, stepup.ErrLocked)
	f.wantState(totpState{failures: 0, lastStep: firstStep, locked: false, disabled: false})
}

func testSignInLockedGood(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	lockSignIn(t, f, at)
	f.refuseSignIn(firstStep, at, stepup.ErrLocked)
	f.refuseSignIn(firstStep, at.Add(stepup.TOTPLockDuration/twice), stepup.ErrLocked)
	f.wantState(totpState{failures: 0, lastStep: 0, locked: false, disabled: false})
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
			wantNoEntries(t, s, r.refusal, r.lockout)
		}
		f.mustSignIn(firstStep+round, at)
	}
	f.wantState(totpState{failures: 0, lastStep: firstStep + twice, locked: false, disabled: false})
}

func testSignInIndependent(t *testing.T, s TOTPStore) {
	t.Helper()
	at := totpAt(startSecond)

	// A step-up lock does not block the sign-in, and does not change.
	f := newFixture(t, s, personOne, factorOne)
	f.drive(stepup.TOTPLockLimit, at)
	f.mustSignIn(firstStep, at)
	f.wantState(totpState{failures: stepup.TOTPLockLimit, lastStep: firstStep, locked: true, disabled: false})

	// A sign-in lock does not stop an attempt of the step-up.
	g := newFixture(t, s, personTwo, "tot-2")
	lockSignIn(t, g, at)
	if a := g.mustBegin(at); a.Count != 1 {
		t.Fatalf("count of the attempt in a sign-in lock = %d, want 1", a.Count)
	}
	g.wantState(totpState{failures: 1, lastStep: 0, locked: false, disabled: false})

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
	f.wantState(totpState{failures: stepup.TOTPDisableLimit, lastStep: 0, locked: true, disabled: true})
}

func testSignInForeignEntry(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	e := foreign(f.entry("signin"))
	err := s.AcceptSignInStep(t.Context(), personOne, factorOne, firstStep, at, e)
	wantErr(t, "sign-in step with an entry of another scope", err, audit.ErrInvalidEntry)
	wantNoEntries(t, s, e.Object)
	f.wantState(totpState{failures: 0, lastStep: 0, locked: false, disabled: false})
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
	f.wantState(totpState{failures: 1, lastStep: 0, locked: false, disabled: false})
}

func testAcceptStepUsed(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	a := f.mustBegin(at)
	f.mustAccept(a, firstStep)
	f.refuseAccept(a, firstStep+1, at, stepup.ErrUsed)
	f.refuseAccept(f.mustBegin(at), firstStep, at, stepup.ErrUsed)
	f.wantState(totpState{failures: 1, lastStep: firstStep, locked: false, disabled: false})
}
