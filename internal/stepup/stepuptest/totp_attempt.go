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
		f.wantState(totpState{failures: want, lastStep: 0, locked: false, disabled: false})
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
	f.wantState(totpState{failures: 0, lastStep: 0, locked: false, disabled: false})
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
	f.wantState(totpState{failures: 0, lastStep: firstStep, locked: false, disabled: false})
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
	f.wantState(totpState{failures: stepup.TOTPLockLimit, lastStep: 0, locked: true, disabled: false})
}

func testUpperLimitDisables(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	_, at := f.drive(stepup.TOTPDisableLimit-1, totpAt(startSecond))
	f.wantState(totpState{failures: stepup.TOTPDisableLimit - 1, lastStep: 0, locked: true, disabled: false})
	if a := f.mustBegin(at); a.Count != stepup.TOTPDisableLimit {
		t.Fatalf("count of the attempt at the upper limit = %d, want %d", a.Count, stepup.TOTPDisableLimit)
	}
	f.wantState(totpState{failures: stepup.TOTPDisableLimit, lastStep: 0, locked: true, disabled: true})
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
	f.wantState(totpState{failures: stepup.TOTPDisableLimit, lastStep: 0, locked: true, disabled: true})
}

func testConcurrentAttempts(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	const calls = stepup.TOTPLockLimit + 5
	errs := atOnce(calls, func(int) error { return f.begin(at).err })
	c := tally(errs, stepup.ErrLocked)
	passed, refused, other := c.passed, c.refused, c.other
	if passed != stepup.TOTPLockLimit || refused != calls-stepup.TOTPLockLimit || other != 0 {
		t.Fatalf("attempts at the same time = %d passed, %d ErrLocked, %d other; want %d, %d, 0",
			passed, refused, other, stepup.TOTPLockLimit, calls-stepup.TOTPLockLimit)
	}
	f.wantState(totpState{failures: stepup.TOTPLockLimit, lastStep: 0, locked: true, disabled: false})

	g := newFixture(t, s, personTwo, "tot-2")
	_, next := g.drive(stepup.TOTPDisableLimit-stepup.TOTPLockLimit, at)
	errs = atOnce(calls*twice, func(int) error { return g.begin(next).err })
	c = tally(errs, stepup.ErrDisabled)
	passed, refused, other = c.passed, c.refused, c.other
	if passed != stepup.TOTPLockLimit || refused != calls*twice-stepup.TOTPLockLimit || other != 0 {
		t.Fatalf("attempts at the upper limit = %d passed, %d ErrDisabled, %d other; want %d, %d, 0",
			passed, refused, other, stepup.TOTPLockLimit, calls*twice-stepup.TOTPLockLimit)
	}
	g.wantState(totpState{failures: stepup.TOTPDisableLimit, lastStep: 0, locked: true, disabled: true})
}

func testGoodCodeResets(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	list, _ := f.drive(someAttempts, totpAt(startSecond))
	f.wantState(totpState{failures: someAttempts, lastStep: 0, locked: false, disabled: false})
	f.mustAccept(list[someAttempts-1], firstStep)
	f.wantState(totpState{failures: 0, lastStep: firstStep, locked: false, disabled: false})
}

func testAcceptAfterReset(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	at := totpAt(startSecond)
	a := f.mustBegin(at)
	if err := s.ResetTOTP(t.Context(), personOne, f.entry("reset")); err != nil {
		t.Fatalf("reset: %v", err)
	}
	f.refuseAccept(a, firstStep, at, stepup.ErrNotFound)
	f.enroll("tot-9", []byte{9})
	f.confirm("tot-9")
	f.refuseAccept(a, firstStep, at, stepup.ErrNotFound)
	f.wantState(totpState{failures: 0, lastStep: 0, locked: false, disabled: false})
	if b := f.mustBegin(at); b.Count != 1 || b.TOTPID != "tot-9" {
		t.Fatalf("attempt on the new factor = %+v, want count 1 on tot-9", b)
	}
}

func testResetDeletes(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	f.enroll("tot-2", []byte{2})
	e := f.entry("reset")
	if err := s.ResetTOTP(t.Context(), personOne, e); err != nil {
		t.Fatalf("reset: %v", err)
	}
	countAbout(t, s, e.Object, 1)
	wantErr(t, "factor after a reset", errOf(s.TOTP(t.Context(), personOne)), stepup.ErrNotFound)
	err := s.ConfirmTOTP(t.Context(), personOne, "tot-2", totpAt(confirmSecond), f.entry("confirm"))
	wantErr(t, "confirm after a reset", err, stepup.ErrNotFound)
}

func testAcceptDisablingAttempt(t *testing.T, s TOTPStore) {
	t.Helper()
	f := newFixture(t, s, personOne, factorOne)
	list, _ := f.drive(stepup.TOTPDisableLimit, totpAt(startSecond))
	last := list[len(list)-1]
	f.wantState(totpState{failures: stepup.TOTPDisableLimit, lastStep: 0, locked: true, disabled: true})
	f.refuseAccept(last, firstStep, last.At, stepup.ErrDisabled)
	f.wantState(totpState{failures: stepup.TOTPDisableLimit, lastStep: 0, locked: true, disabled: true})
}
