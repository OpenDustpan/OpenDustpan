package stepuptest

import (
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
)

func testBeginCounts(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	for want := 1; want <= 3; want++ {
		b := f.begin(at)
		if b.err != nil || b.attempt.Count != want {
			t.Fatalf("attempt %d = count %d, err %v; want count %d", want, b.attempt.Count, b.err, want)
		}
		countAbout(t, s, b.entry, 1)
		countAbout(t, s, b.lockout, 0)
		f.wantState(want, confirmStep, stateActive)
	}
}

func testBeginForeignLockout(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	e := f.entry("attempt")
	l := foreign(f.entry("lockout"))
	_, err := s.BeginTOTPAttempt(t.Context(), personOne, at, e, l)
	wantErr(t, "attempt with a lockout entry of another scope", err, audit.ErrInvalidEntry)
	wantNoEntries(t, s, e.Object, l.Object)
	f.wantState(0, confirmStep, stateActive)
	if a := f.mustBegin(at); a.Count != 1 {
		t.Fatalf("count of the next attempt = %d, want 1", a.Count)
	}
}

func testLockUntilEnd(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	for range smallBatch {
		b := f.begin(at)
		if b.err != nil {
			t.Fatalf("attempt below the lock limit: %v", b.err)
		}
		countAbout(t, s, b.lockout, 0)
	}
	b := f.begin(at)
	if b.err != nil || b.attempt.Count != stepup.TOTPLockLimit {
		t.Fatalf("attempt at the lock limit = count %d, err %v; want a pass", b.attempt.Count, b.err)
	}
	countAbout(t, s, b.lockout, 1)
	until := f.factorNow().LockedUntil
	if !until.After(at) {
		t.Fatalf("locked until %s, want a time after %s", until, at)
	}
	if got := f.begin(until.Add(-time.Millisecond)); !errors.Is(got.err, stepup.ErrLocked) {
		t.Fatalf("attempt before the end of the lock: err = %v, want ErrLocked", got.err)
	}
	if a := f.mustBegin(until); a.Count != stepup.TOTPLockLimit+1 {
		t.Fatalf("count of the attempt at the end of the lock = %d, want %d", a.Count, stepup.TOTPLockLimit+1)
	}
}

func testLockLimitAccepts(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	list, _ := f.drive(stepup.TOTPLockLimit, at)
	last := list[len(list)-1]
	if last.Count != stepup.TOTPLockLimit {
		t.Fatalf("count of the last attempt = %d, want %d", last.Count, stepup.TOTPLockLimit)
	}
	f.mustAccept(last, firstStep)
	f.wantState(0, firstStep, stateActive)
	if a := f.mustBegin(at); a.Count != 1 {
		t.Fatalf("count after the good code = %d, want 1", a.Count)
	}
}

func testAfterLockLimit(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	f.drive(stepup.TOTPLockLimit, at)
	for range 2 {
		if b := f.begin(at); !errors.Is(b.err, stepup.ErrLocked) {
			t.Fatalf("attempt after the lock limit: err = %v, want ErrLocked", b.err)
		}
	}
	f.wantState(stepup.TOTPLockLimit, confirmStep, stateLocked)
}

func testUpperLimitDisables(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	_, at := f.drive(stepup.TOTPDisableLimit-1, totpAt(startSecond))
	f.wantState(stepup.TOTPDisableLimit-1, confirmStep, stateLocked)
	if a := f.mustBegin(at); a.Count != stepup.TOTPDisableLimit {
		t.Fatalf("count of the attempt at the upper limit = %d, want %d", a.Count, stepup.TOTPDisableLimit)
	}
	f.wantState(stepup.TOTPDisableLimit, confirmStep, stateDisabled)
}

func testAfterUpperLimit(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	_, at := f.drive(stepup.TOTPDisableLimit, totpAt(startSecond))
	for range 2 {
		if b := f.begin(at.Add(day)); !errors.Is(b.err, stepup.ErrDisabled) {
			t.Fatalf("attempt after the upper limit: err = %v, want ErrDisabled", b.err)
		}
	}
	f.wantState(stepup.TOTPDisableLimit, confirmStep, stateDisabled)
}

func testConcurrentAttempts(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	const calls = stepup.TOTPLockLimit + 5
	errs := atOnce(calls, func(int) error { return f.begin(at).err })
	got := tally(errs, stepup.ErrLocked)
	if got.passed != stepup.TOTPLockLimit || got.refused != calls-stepup.TOTPLockLimit || got.other != 0 {
		t.Fatalf("attempts at the same time = %d passed, %d ErrLocked, %d other; want %d, %d, 0",
			got.passed, got.refused, got.other, stepup.TOTPLockLimit, calls-stepup.TOTPLockLimit)
	}
	f.wantState(stepup.TOTPLockLimit, confirmStep, stateLocked)

	g := newFixture(t, s, personTwo, factorTwo)
	_, next := g.drive(stepup.TOTPDisableLimit-stepup.TOTPLockLimit, at)
	errs = atOnce(calls*twice, func(int) error { return g.begin(next).err })
	got = tally(errs, stepup.ErrDisabled)
	if got.passed != stepup.TOTPLockLimit || got.refused != calls*twice-stepup.TOTPLockLimit || got.other != 0 {
		t.Fatalf("attempts at the upper limit = %d passed, %d ErrDisabled, %d other; want %d, %d, 0",
			got.passed, got.refused, got.other, stepup.TOTPLockLimit, calls*twice-stepup.TOTPLockLimit)
	}
	g.wantState(stepup.TOTPDisableLimit, confirmStep, stateDisabled)
}

func testGoodCodeResets(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	list, _ := f.drive(someAttempts, totpAt(startSecond))
	f.wantState(someAttempts, confirmStep, stateActive)
	f.mustAccept(list[someAttempts-1], firstStep)
	f.wantState(0, firstStep, stateActive)
}

func testAcceptAfterReset(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	a := f.mustBegin(at)
	resetErr := s.ResetTOTP(
		t.Context(),
		personOne,
		f.successEntry("reset"),
		f.entry("reset-refusal"),
	)
	if resetErr != nil {
		t.Fatalf("reset: %v", resetErr)
	}
	f.refuseAccept(a, firstStep, at, stepup.ErrNotFound)
	f.enroll(factorNine, []byte{9})
	f.confirm(factorNine)
	f.refuseAccept(a, firstStep, at, stepup.ErrNotFound)
	f.wantState(0, confirmStep, stateActive)
	if b := f.mustBegin(at); b.Count != 1 || b.TOTPID != factorNine {
		t.Fatalf("attempt on the new factor = %+v, want count 1 on tot-9", b)
	}
}

func testResetDeletes(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	f.enroll(factorTwo, []byte{2})
	e := f.successEntry("reset")
	if err := s.ResetTOTP(t.Context(), personOne, e, f.entry("reset-refusal")); err != nil {
		t.Fatalf("reset: %v", err)
	}
	countAbout(t, s, e.Object, 1)
	wantErr(t, "factor after a reset", errOf(s.TOTP(t.Context(), personOne)), stepup.ErrNotFound)
	_, err := s.ConfirmTOTP(
		t.Context(),
		stepup.TOTPConfirm{
			PersonID:   personOne,
			ID:         factorTwo,
			Step:       confirmStep,
			At:         totpAt(confirmSecond),
			Generation: 0,
		},
		f.successEntry("confirm"),
		f.entry("confirm"),
	)
	wantErr(t, "confirm after a reset", err, stepup.ErrNotFound)
}

func testAcceptDisablingAttempt(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	list, _ := f.drive(stepup.TOTPDisableLimit, totpAt(startSecond))
	last := list[len(list)-1]
	f.wantState(stepup.TOTPDisableLimit, confirmStep, stateDisabled)
	f.refuseAccept(last, firstStep, last.At, stepup.ErrDisabled)
	f.wantState(stepup.TOTPDisableLimit, confirmStep, stateDisabled)
}
