package stepuptest_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/stepup/stepuptest"
)

// TestCaseNames checks that each case name of each suite is set and unique,
// because a subtest name that repeats hides a case, and that no name is in
// two lists.
func TestCaseNames(t *testing.T) {
	t.Parallel()

	suites := []struct {
		name  string
		names []string
	}{
		{name: "store", names: stepuptest.CaseNames()},
		{name: "totp", names: stepuptest.TOTPCaseNames()},
		{name: "verifier", names: stepuptest.VerifierCaseNames()},
	}

	seen := map[string]string{}

	for _, s := range suites {
		if len(s.names) == 0 {
			t.Fatalf("the suite %q has no case", s.name)
		}

		for _, name := range s.names {
			if name == "" {
				t.Fatalf("a case of the suite %q has no name", s.name)
			}

			if other, ok := seen[name]; ok {
				t.Fatalf("the case name %q is in the lists %q and %q", name, other, s.name)
			}

			seen[name] = s.name
		}
	}
}

// TestRunTOTPFake runs the TOTP suite against a fake store that keeps each
// rule.
func TestRunTOTPFake(t *testing.T) {
	t.Parallel()

	stepuptest.RunTOTP(t, func(*testing.T) stepuptest.TOTPStore { return newFakeStore() })
}

// TestTOTPCasesHaveTeeth checks that a store that breaks one rule fails the
// case of that rule.
func TestTOTPCasesHaveTeeth(t *testing.T) {
	t.Parallel()

	broken := []struct {
		name   string
		caseOf string
		f      fault
	}{
		{
			"a sign-in step that counts a step-up failure",
			"AcceptSignInStep: the failure count, the lock and the disable stay as they were",
			signInCountsFailure,
		},
		{
			"a sign-in step that accepts a disabled factor",
			"AcceptSignInStep: a factor that the step-up failures disabled refuses the step with ErrDisabled and " +
				"appends one refusal entry",
			signInIgnoresDisable,
		},
		{
			"a used sign-in step with no entry",
			"AcceptSignInStep: an equal or lower step fails with ErrUsed and appends one refusal entry",
			signInUsedSilently,
		},
		{
			"a sign-in step of a factor that is not active with no entry",
			"AcceptSignInStep: a factor that is not active fails with ErrNotFound and appends one refusal entry",
			signInNotFoundSilently,
		},
		{
			"a failed check of a factor that is not active with no entry",
			"AcceptSignInStep: a failed check on a factor that is not active fails with ErrNotFound and appends " +
				"one refusal entry",
			signInFailNotFoundSilently,
		},
		{
			"a sign-in step with a check and a store apart",
			"AcceptSignInStep: two calls at the same time with one step: one wins",
			signInRacy,
		},
		{
			"a sign-in lock that is never set",
			"AcceptSignInStep: the fifth failed check across five pending sign-ins locks the sign-in of the " +
				"factor and appends one entry",
			signInNeverLocks,
		},
		{
			"a sign-in count that never starts again after a lock",
			"AcceptSignInStep: the lock ends TOTPLockDuration after it began",
			signInNeverRestarts,
		},
		{
			"a sign-in step that a lock does not refuse",
			"AcceptSignInStep: a locked factor refuses a good code with ErrLocked and appends one refusal entry",
			signInAcceptsWhenLocked,
		},
		{
			"a sign-in refusal with no entry",
			"AcceptSignInStep: a locked factor refuses a good code with ErrLocked and appends one refusal entry",
			signInRefusesSilently,
		},
		{
			"a failed check that counts while locked",
			"AcceptSignInStep: a failed check while locked counts nothing and appends one refusal entry",
			signInCountsWhileLocked,
		},
		{
			"a failed check that the lock refuses with no entry",
			"AcceptSignInStep: a failed check while locked counts nothing and appends one refusal entry",
			signInFailRefusesSilently,
		},
		{
			"a good sign-in step that keeps the sign-in count",
			"AcceptSignInStep: a success sets the sign-in count to 0",
			signInKeepsCount,
		},
		{
			"a sign-in failure that counts on the step-up",
			"AcceptSignInStep: a step-up lock does not change the sign-in count and a sign-in lock does not " +
				"change a step-up counter",
			signInSharesStepUp,
		},
		{
			"an accept that keeps the reservation",
			"an accept of a consumed reservation fails with ErrUsed, also with a higher step, and changes nothing",
			acceptKeepsReservation,
		},
		{
			"an accept that skips the record",
			"an accept with a fabricated reservation, or one whose person, factor, count or times differ from " +
				"the record, fails with ErrNotFound and changes nothing",
			acceptSkipsRecord,
		},
		{
			"an accept after the expiry",
			"an accept after the expiry of the reservation fails with ErrExpired and changes nothing",
			acceptIgnoresExpiry,
		},
		{
			"an accept of a stale reservation of a disabled factor",
			"disabled factor with a stale reservation",
			acceptIgnoresDisable,
		},
		{
			"an accept of a stale reservation of a disabled factor with no entry",
			"disabled factor with a stale reservation",
			acceptRefusesSilently,
		},
		{
			"a good code that keeps the failure count",
			"a good code sets the failure count to 0",
			acceptKeepsFailures,
		},
		{
			"an accept that refuses a missing or expired reservation with no entry",
			"AcceptStep: a reservation that is not found or is expired fails with ErrNotFound or ErrExpired and " +
				"appends one refusal entry",
			acceptRefusesSilently,
		},
		{
			"an accept that refuses a used reservation or step with no entry",
			"AcceptStep: a consumed reservation or a step that is not higher fails with ErrUsed and appends one " +
				"refusal entry",
			acceptRefusesSilently,
		},
		{
			"an accept with a check and a consume apart",
			"two accepts at the same time with one step: one wins",
			acceptRacy,
		},
		{
			"an attempt that never locks",
			"wrong codes in a row lock the factor until the lockout ends",
			beginNeverLocks,
		},
		{
			"an attempt that never disables",
			"wrong codes up to the upper limit disable the factor",
			beginNeverDisables,
		},
		{
			"an attempt that counts when the lock refuses it",
			"an attempt after the lock limit fails with ErrLocked and counts nothing",
			beginCountsWhenLocked,
		},
		{
			"an attempt that the lock refuses with no entry",
			"an attempt after the lock limit fails with ErrLocked and counts nothing",
			beginRefusesSilently,
		},
		{
			"an attempt with no active factor and no entry",
			"a person with no active factor is ErrNotFound",
			beginRefusesSilently,
		},
		{
			"an attempt that the disable refuses with no entry",
			"an attempt after the upper limit fails with ErrDisabled and counts nothing",
			beginRefusesSilently,
		},
		{
			"an attempt with a check and a count apart",
			"concurrent attempts never pass the lock limit or the upper limit",
			beginRacy,
		},
		{
			"a confirm that keeps the earlier factor",
			"a confirm makes the pending factor active, deletes the earlier factor and appends one entry",
			confirmKeepsEarlier,
		},
		{
			"a confirm after the wait",
			"a confirm after the pending expiry fails with ErrExpired",
			confirmIgnoresExpiry,
		},
		{
			"an enroll that checks no field",
			"an enroll with an empty field or a factor that is not pending fails with ErrInvalid",
			enrollAcceptsAnything,
		},
		{
			"an enroll that overwrites a used ID",
			"an enroll with a factor ID that is in use fails with ErrInvalid and changes nothing",
			enrollOverwritesID,
		},
		{
			"an enroll that refuses with no entry",
			"an enroll with an empty field or a factor that is not pending fails with ErrInvalid",
			refusalWritesNoEntry,
		},
		{
			"an enroll of a used ID that refuses with no entry",
			"an enroll with a factor ID that is in use fails with ErrInvalid and changes nothing",
			refusalWritesNoEntry,
		},
		{
			"a confirm after the wait that refuses with no entry",
			"a confirm after the pending expiry fails with ErrExpired",
			refusalWritesNoEntry,
		},
		{
			"a confirm with no pending factor that refuses with no entry",
			"a confirm with no pending factor fails with ErrNotFound",
			refusalWritesNoEntry,
		},
		{
			"a reset that refuses with no entry",
			"a reset deletes the active and the pending factor and appends one entry",
			refusalWritesNoEntry,
		},
		{
			"a reset that keeps the pending factor",
			"a reset deletes the active and the pending factor and appends one entry",
			resetKeepsPending,
		},
		{
			"a reset that keeps the reservations",
			"a reset or a new active factor ends the reservations of the earlier factor",
			resetKeepsReservations,
		},
		{
			"an enroll for a person that does not exist",
			"EnrollTOTP: a person that does not exist fails with ErrInvalid and appends one entry",
			enrollAcceptsUnknownPerson,
		},
		{
			"an enroll for a principal that is not a person",
			"EnrollTOTP: a principal that is not a person fails with ErrInvalid, wrapped with " +
				"principal.ErrNotFound, and stores no factor",
			enrollAcceptsNotPerson,
		},
		{
			"an attempt with a person ID that is not valid",
			"BeginTOTPAttempt: a person ID that is not valid fails with ErrInvalid and appends one entry",
			beginAcceptsBadID,
		},
		{
			"a sign-in step with an ID that is not valid",
			"AcceptSignInStep: a person ID or a factor ID that is not valid fails with ErrInvalid and appends one " +
				"refusal entry",
			signInAcceptsBadID,
		},
		{
			"a failed check with an ID that is not valid",
			"FailSignInStep: a person ID or a factor ID that is not valid fails with ErrInvalid and appends one " +
				"refusal entry",
			signInFailAcceptsBadID,
		},
		{
			"an accept that takes a refusal entry of another scope",
			"AcceptStep: a refusal entry of another scope fails with ErrInvalidEntry, does not consume the " +
				"reservation and appends no entry",
			acceptTakesOtherScope,
		},
		{
			"a reset with a person ID that is not valid",
			"ResetTOTP: a person ID that is not valid fails with ErrInvalid and appends one entry",
			resetAcceptsBadID,
		},
		{
			"an accept that does not compare a copy with the record",
			"AcceptStep: a copy of a live reservation with a changed count, time, expiry or factor ID fails " +
				"with ErrNotFound and does not consume the reservation",
			acceptSkipsRecord,
		},
	}

	for _, b := range broken {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()

			err := stepuptest.CheckTOTPCase(t.Context(), newFakeStore(b.f), b.caseOf)
			if err == nil {
				t.Fatalf("the case %q passes against a store that breaks its rule", b.caseOf)
			}

			// Any other error (an unknown case name, a store that fails to
			// start) says nothing about the teeth of the case.
			if !errors.Is(err, stepuptest.ErrTOTPCaseFailed) {
				t.Fatalf("the case %q: got %v, want %v", b.caseOf, err, stepuptest.ErrTOTPCaseFailed)
			}
		})
	}
}

// TestCheckTOTPCaseUnknown checks that a name that is not a case is
// ErrNotTOTPCase. Any other error (a store that fails to start) fails the test.
func TestCheckTOTPCaseUnknown(t *testing.T) {
	t.Parallel()

	err := stepuptest.CheckTOTPCase(t.Context(), newFakeStore(), "no such case")
	if !errors.Is(err, stepuptest.ErrNotTOTPCase) {
		t.Fatalf("an unknown case name: got %v, want %v", err, stepuptest.ErrNotTOTPCase)
	}
}
