package stepuptest

import (
	"context"
	"errors"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
)

// The names of the TOTP sign-in cases. caseNames lists them, and
// CheckSignInCase runs their bodies.
const (
	signInStepHigherName   = "AcceptSignInStep: a higher step passes and sets the last step"
	signInStepEqualName    = "AcceptSignInStep: an equal or lower step fails with ErrUsed and keeps the last step"
	signInStepInactiveName = "AcceptSignInStep: a factor that is not active fails with ErrNotFound"
	signInStepCountName    = "AcceptSignInStep: the failure count, the lock and the disable stay as they were"
	signInStepRaceName     = "AcceptSignInStep: two calls at the same time with one step: one wins"
)

const (
	signInPerson      = "prn-totp-sign-in"
	signInOtherPerson = "prn-totp-no-factor"
	signInFactor      = "tot-totp-sign-in"
	signInOtherFactor = "tot-totp-other"
	// signInMaxAttempts bounds the wrong codes that a case sends to reach a
	// lock or a disable. It does not depend on the limits of a store.
	signInMaxAttempts = 20
	// signInRacers is the count of calls that a race case starts at once.
	signInRacers = 2

	signInYear = 2026
	signInDay  = 25
	signInHour = 12

	signInEarlier int64 = 4
	signInFirst   int64 = 5
	signInSecond  int64 = 6
	signInThird   int64 = 7
)

// signInCheck runs one sign-in case against s. It passes each failure to
// fail and keeps going.
type signInCheck func(ctx context.Context, s stepup.TOTPStore, fail func(format string, args ...any))

// signInCheckFor returns the check of a sign-in case by its name.
func signInCheckFor(name string) (signInCheck, bool) {
	switch name {
	case signInStepHigherName:
		return checkSignInHigher, true
	case signInStepEqualName:
		return checkSignInEqual, true
	case signInStepInactiveName:
		return checkSignInInactive, true
	case signInStepCountName:
		return checkSignInCounters, true
	case signInStepRaceName:
		return checkSignInRace, true
	default:
		return nil, false
	}
}

// CheckSignInCase runs the sign-in case named name against s, and it passes
// each failure to fail. A name that is not a sign-in case is a failure. The
// suite's Run calls it with t.Errorf. A test of the suite can pass its own
// recorder.
func CheckSignInCase(ctx context.Context, s stepup.TOTPStore, name string, fail func(format string, args ...any)) {
	check, ok := signInCheckFor(name)
	if !ok {
		fail("%q is not a sign-in case", name)

		return
	}

	check(ctx, s, fail)
}

// signInNow returns the time of the sign-in cases.
func signInNow() time.Time {
	return time.Date(signInYear, time.November, signInDay, signInHour, 0, 0, 0, time.UTC)
}

// signInEntry returns a valid audit entry for one step of a sign-in case.
func signInEntry(at time.Time, action string) audit.Entry {
	return audit.Entry{
		At:            at,
		Namespace:     audit.ServerScope,
		Subject:       signInPerson,
		IDPSubject:    "",
		TokenID:       "",
		Action:        action,
		Object:        "totp:" + signInFactor,
		Version:       "",
		ValuePath:     "",
		ValueCount:    nil,
		Changes:       nil,
		SourceIP:      "",
		UserAgent:     "",
		Channel:       audit.ChannelAPI,
		Kind:          audit.KindChange,
		Outcome:       audit.OutcomeSuccess,
		RequestID:     "",
		ObjectID:      "",
		PrevHash:      "",
		Hash:          "",
		Sequence:      0,
		FenceVersion:  0,
		PrincipalKind: "",
		JobID:         "",
		Reason:        "",
		Origin:        nil,
	}
}

// enrollFactor stores a pending factor for the person of the sign-in cases.
func enrollFactor(ctx context.Context, s stepup.TOTPStore, at time.Time, fail func(format string, args ...any)) bool {
	f := stepup.TOTP{
		ID:           signInFactor,
		PersonID:     signInPerson,
		Sealed:       []byte("sealed-secret"),
		Pending:      true,
		PendingUntil: at.Add(time.Hour),
		LastStep:     0,
		Failures:     0,
		LockedUntil:  time.Time{},
		Disabled:     false,
	}

	if err := s.EnrollTOTP(ctx, f, signInEntry(at, "person:enroll-totp")); err != nil {
		fail("enroll the factor: %v", err)

		return false
	}

	return true
}

// confirmFactor makes the pending factor of the sign-in cases active.
func confirmFactor(ctx context.Context, s stepup.TOTPStore, at time.Time, fail func(format string, args ...any)) bool {
	if err := s.ConfirmTOTP(ctx, signInPerson, signInFactor, at, signInEntry(at, "person:confirm-totp")); err != nil {
		fail("confirm the factor: %v", err)

		return false
	}

	return true
}

// enrollActiveFactor enrolls the factor and confirms it.
func enrollActiveFactor(
	ctx context.Context,
	s stepup.TOTPStore,
	at time.Time,
	fail func(format string, args ...any),
) bool {
	return enrollFactor(ctx, s, at, fail) && confirmFactor(ctx, s, at, fail)
}

// checkLastStep reports a last step of the factor that is not want.
func checkLastStep(ctx context.Context, s stepup.TOTPStore, want int64, fail func(format string, args ...any)) {
	f, err := s.TOTP(ctx, signInPerson)
	if err != nil {
		fail("read the factor: %v", err)

		return
	}

	if f.LastStep != want {
		fail("the last step is %d, want %d", f.LastStep, want)
	}
}

// checkSignInHigher runs the case of a higher step.
func checkSignInHigher(ctx context.Context, s stepup.TOTPStore, fail func(format string, args ...any)) {
	if !enrollActiveFactor(ctx, s, signInNow(), fail) {
		return
	}

	if err := s.AcceptSignInStep(ctx, signInPerson, signInFactor, signInFirst); err != nil {
		fail("accept step %d: %v", signInFirst, err)

		return
	}

	checkLastStep(ctx, s, signInFirst, fail)

	if err := s.AcceptSignInStep(ctx, signInPerson, signInFactor, signInSecond); err != nil {
		fail("accept step %d: %v", signInSecond, err)

		return
	}

	checkLastStep(ctx, s, signInSecond, fail)
}

// checkSignInEqual runs the case of an equal or a lower step.
func checkSignInEqual(ctx context.Context, s stepup.TOTPStore, fail func(format string, args ...any)) {
	if !enrollActiveFactor(ctx, s, signInNow(), fail) {
		return
	}

	if err := s.AcceptSignInStep(ctx, signInPerson, signInFactor, signInFirst); err != nil {
		fail("accept step %d: %v", signInFirst, err)

		return
	}

	for _, step := range []int64{signInFirst, signInEarlier} {
		if err := s.AcceptSignInStep(ctx, signInPerson, signInFactor, step); !errors.Is(err, stepup.ErrUsed) {
			fail("accept step %d: got %v, want ErrUsed", step, err)
		}
	}

	checkLastStep(ctx, s, signInFirst, fail)
}

// checkSignInInactive runs the case of a factor that is not active.
func checkSignInInactive(ctx context.Context, s stepup.TOTPStore, fail func(format string, args ...any)) {
	at := signInNow()

	if !enrollFactor(ctx, s, at, fail) {
		return
	}

	if err := s.AcceptSignInStep(ctx, signInPerson, signInFactor, signInFirst); !errors.Is(err, stepup.ErrNotFound) {
		fail("a pending factor: got %v, want ErrNotFound", err)
	}

	if !confirmFactor(ctx, s, at, fail) {
		return
	}

	err := s.AcceptSignInStep(ctx, signInPerson, signInOtherFactor, signInSecond)
	if !errors.Is(err, stepup.ErrNotFound) {
		fail("an ID that is not the active factor: got %v, want ErrNotFound", err)
	}

	err = s.AcceptSignInStep(ctx, signInOtherPerson, signInFactor, signInSecond)
	if !errors.Is(err, stepup.ErrNotFound) {
		fail("a person with no factor: got %v, want ErrNotFound", err)
	}

	checkLastStep(ctx, s, 0, fail)
}

// checkSignInCounters checks that a sign-in step changes no counter of the
// step-up. It locks and then disables the factor with wrong codes, and it
// sends a step that is not higher after each of them.
func checkSignInCounters(ctx context.Context, s stepup.TOTPStore, fail func(format string, args ...any)) {
	at := signInNow()

	if !enrollActiveFactor(ctx, s, at, fail) {
		return
	}

	if !acceptKeepsCounters(ctx, s, signInFirst, nil, fail) {
		return
	}

	if !driveToLock(ctx, s, at, fail) {
		return
	}

	if !acceptKeepsCounters(ctx, s, signInFirst, stepup.ErrUsed, fail) {
		return
	}

	if !acceptKeepsCounters(ctx, s, signInSecond, nil, fail) {
		return
	}

	if !driveToDisable(ctx, s, at, fail) {
		return
	}

	if !acceptKeepsCounters(ctx, s, signInSecond, stepup.ErrUsed, fail) {
		return
	}

	acceptKeepsCounters(ctx, s, signInThird, nil, fail)
}

// acceptKeepsCounters sends one sign-in step. It checks that the step returns
// want, and that the failure count, the lock and the disable stay.
func acceptKeepsCounters(
	ctx context.Context,
	s stepup.TOTPStore,
	step int64,
	want error,
	fail func(format string, args ...any),
) bool {
	before, err := s.TOTP(ctx, signInPerson)
	if err != nil {
		fail("read the factor before step %d: %v", step, err)

		return false
	}

	if got := s.AcceptSignInStep(ctx, signInPerson, signInFactor, step); !errors.Is(got, want) {
		fail("accept step %d: got %v, want %v", step, got, want)

		return false
	}

	after, err := s.TOTP(ctx, signInPerson)
	if err != nil {
		fail("read the factor after step %d: %v", step, err)

		return false
	}

	ok := true

	if after.Failures != before.Failures {
		fail("step %d changed the failure count from %d to %d", step, before.Failures, after.Failures)

		ok = false
	}

	if !after.LockedUntil.Equal(before.LockedUntil) {
		fail("step %d changed the lock from %s to %s", step, before.LockedUntil, after.LockedUntil)

		ok = false
	}

	if after.Disabled != before.Disabled {
		fail("step %d changed the disable from %t to %t", step, before.Disabled, after.Disabled)

		ok = false
	}

	return ok
}

// driveToLock sends wrong codes until the factor is locked.
func driveToLock(ctx context.Context, s stepup.TOTPStore, at time.Time, fail func(format string, args ...any)) bool {
	for range signInMaxAttempts {
		attempt := signInEntry(at, "person:totp-attempt")
		lockout := signInEntry(at, "person:totp-lockout")

		_, err := s.BeginTOTPAttempt(ctx, signInPerson, at, attempt, lockout)
		if errors.Is(err, stepup.ErrLocked) {
			return true
		}

		if err != nil {
			fail("begin an attempt: %v", err)

			return false
		}
	}

	fail("the factor did not lock after %d attempts", signInMaxAttempts)

	return false
}

// driveToDisable sends wrong codes, each after the lock ends, until the
// factor is disabled.
func driveToDisable(ctx context.Context, s stepup.TOTPStore, at time.Time, fail func(format string, args ...any)) bool {
	for range signInMaxAttempts {
		f, err := s.TOTP(ctx, signInPerson)
		if err != nil {
			fail("read the factor: %v", err)

			return false
		}

		if f.Disabled {
			return true
		}

		when := at
		if f.LockedUntil.After(when) {
			when = f.LockedUntil.Add(time.Second)
		}

		attempt := signInEntry(when, "person:totp-attempt")
		lockout := signInEntry(when, "person:totp-lockout")

		_, err = s.BeginTOTPAttempt(ctx, signInPerson, when, attempt, lockout)
		if err != nil && !errors.Is(err, stepup.ErrLocked) {
			fail("begin an attempt: %v", err)

			return false
		}
	}

	fail("the factor did not disable after %d attempts", signInMaxAttempts)

	return false
}

// checkSignInRace runs the case of two calls at the same time with one step.
func checkSignInRace(ctx context.Context, s stepup.TOTPStore, fail func(format string, args ...any)) {
	if !enrollActiveFactor(ctx, s, signInNow(), fail) {
		return
	}

	errs := make([]error, signInRacers)

	var wg sync.WaitGroup

	for i := range errs {
		wg.Go(func() {
			errs[i] = s.AcceptSignInStep(ctx, signInPerson, signInFactor, signInThird)
		})
	}

	wg.Wait()

	wins := 0

	for _, err := range errs {
		if err == nil {
			wins++
		}

		if err != nil && !errors.Is(err, stepup.ErrUsed) {
			fail("a call failed with %v, want ErrUsed", err)
		}
	}

	if wins != 1 {
		fail("%d calls passed, want exactly one", wins)
	}
}
