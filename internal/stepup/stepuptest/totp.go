package stepuptest

import (
	"errors"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TOTPStore is every persistence port the TOTP suite exercises.
type TOTPStore interface {
	stepup.TOTPStore
	audit.Store
	principal.RecordStore
}

// The sizes and the times that the helpers of this file use.
const (
	auditPageSize      = 100
	pendingUntilSecond = 30
	entrySecond        = 40
)

// The generations and the counts of the checks of one factor.
const (
	// secondGeneration is the session generation after the fixture confirms one factor.
	secondGeneration uint64 = 2
	// thirdGeneration is the generation after a remove or a confirm.
	thirdGeneration uint64 = 3
	// otherGeneration is a generation that the stores refuse.
	otherGeneration uint64 = 9
	// twoEntries is the count of entries of one ended code.
	twoEntries = 2
	// bumpRounds is the count of confirms in TestConfirmBumps.
	bumpRounds uint64 = 2
)

// TOTPFactory returns a fresh, empty store for one subtest.
type TOTPFactory func(t *testing.T) TOTPStore

// totpCase is one case of the TOTP suite.
type totpCase struct {
	name string
	test func(t *testing.T, s TOTPStore)
}

func totpFactorCases() []totpCase {
	return append(totpFactorKindCases(), totpFactorReservationCases()...)
}

func totpFactorKindCases() []totpCase {
	return []totpCase{
		{
			name: "an enrolled factor is pending and stores and returns the sealed bytes unchanged",
			test: testEnrollSealed,
		},
		{
			name: "an enroll with an empty field or a factor that is not pending fails with ErrInvalid",
			test: testEnrollInvalid,
		},
		{
			name: "an enroll with a factor ID that is in use fails with ErrInvalid and changes nothing",
			test: testEnrollIDInUse,
		},
		{name: "a pending factor does not replace the active factor", test: testPendingKeepsActive},
		{
			name: "a confirm makes the pending factor active, deletes the earlier factor and appends one entry",
			test: testConfirmActivates,
		},
		{name: "a confirm after the pending expiry fails with ErrExpired", test: testConfirmExpired},
		{name: "a confirm with a step below 1 fails with ErrInvalid and activates nothing", test: testConfirmBadStep},
		{name: "the code of a confirm works once", test: testConfirmStepOnce},
		{name: "a confirm adds 1 to the session generation of the person", test: testConfirmBumps},
		{
			name: "a confirm that expects another session generation fails with ErrGenerationChanged and writes nothing",
			test: testConfirmOtherGeneration,
		},
		{name: "the pending factor can be read, and is gone after its confirm", test: testPendingRead},
	}
}

func totpFactorReservationCases() []totpCase {
	return []totpCase{
		{name: "a confirm with no pending factor fails with ErrNotFound", test: testConfirmNoPending},
		{name: "a person with no active factor is ErrNotFound", test: testNoActiveFactor},
		{name: "an accepted step cannot be accepted again", test: testAcceptedStepOnce},
		{name: "a begun attempt records a reservation with an ID and an expiry", test: testBeginRecordsReservation},
		{
			name: "an accept with a fabricated reservation, or one whose person, factor, count or times differ from the record, fails with ErrNotFound and changes nothing",
			test: testAcceptFabricated,
		},
		{
			name: "an accept of a consumed reservation fails with ErrUsed, also with a higher step, and changes nothing",
			test: testAcceptConsumed,
		},
		{
			name: "an accept after the expiry of the reservation fails with ErrExpired and changes nothing",
			test: testAcceptExpired,
		},
		{
			name: "an accept with a step that is not higher consumes the reservation, keeps the failure count and a retry fails",
			test: testAcceptNotHigher,
		},
		{name: "a valid reservation still passes after a lock that the same attempt set", test: testPassAfterOwnLock},
		{
			name: "a valid reservation still passes after a lock that a concurrent attempt set",
			test: testPassAfterConcurrentLock,
		},
		{name: "disabled factor with a stale reservation", test: testDisabledStale},
		{
			name: "disabled factor with a consumed reservation fails with ErrDisabled and consumes nothing",
			test: testDisabledConsumed,
		},
		{
			name: "disabled factor with an expired reservation fails with ErrDisabled and consumes nothing",
			test: testDisabledExpired,
		},
		{
			name: "disabled factor with a replayed step fails with ErrDisabled and consumes nothing",
			test: testDisabledReplayedStep,
		},
		{
			name: "a reset or a new active factor ends the reservations of the earlier factor",
			test: testResetEndsReservations,
		},
		{name: "an earlier step than the last accepted step fails with ErrUsed", test: testEarlierStep},
		{name: "two accepts at the same time with one step: one wins", test: testTwoAcceptsOneStep},
	}
}

func totpAttemptCases() []totpCase {
	cases := totpCountCases()
	cases = append(cases, totpSignInCases()...)

	return append(cases, totpRefusalCases()...)
}

func totpCountCases() []totpCase {
	return []totpCase{
		{name: "each begun attempt counts as a failure and appends its entry", test: testBeginCounts},
		{
			name: "an attempt with a lockout entry of another scope fails with audit.ErrInvalidEntry and counts nothing",
			test: testBeginForeignLockout,
		},
		{name: "wrong codes in a row lock the factor until the lockout ends", test: testLockUntilEnd},
		{name: "the attempt at the lock limit accepts a good code", test: testLockLimitAccepts},
		{name: "an attempt after the lock limit fails with ErrLocked and counts nothing", test: testAfterLockLimit},
		{name: "wrong codes up to the upper limit disable the factor", test: testUpperLimitDisables},
		{name: "an attempt after the upper limit fails with ErrDisabled and counts nothing", test: testAfterUpperLimit},
		{name: "concurrent attempts never pass the lock limit or the upper limit", test: testConcurrentAttempts},
		{name: "a good code sets the failure count to 0", test: testGoodCodeResets},
		{name: "an accept after a reset or a new active factor fails with ErrNotFound", test: testAcceptAfterReset},
		{name: "a reset deletes the active and the pending factor and appends one entry", test: testResetDeletes},
		{
			name: "an accept of the reservation of the attempt that disabled the factor fails with ErrDisabled and appends one refusal entry",
			test: testAcceptDisablingAttempt,
		},
	}
}

func totpSignInCases() []totpCase {
	return []totpCase{
		{name: "AcceptSignInStep: a higher step passes and sets the last step", test: testSignInHigher},
		{
			name: "AcceptSignInStep: an equal or lower step fails with ErrUsed and appends one refusal entry",
			test: testSignInUsed,
		},
		{
			name: "AcceptSignInStep: a factor that is not active fails with ErrNotFound and appends one refusal entry",
			test: testSignInNotActive,
		},
		{
			name: "AcceptSignInStep: a failed check on a factor that is not active fails with ErrNotFound and appends one refusal entry",
			test: testSignInFailNotActive,
		},
		{
			name: "AcceptSignInStep: the failure count, the lock and the disable stay as they were",
			test: testSignInCountersStay,
		},
		{name: "AcceptSignInStep: two calls at the same time with one step: one wins", test: testSignInTwoAtOnce},
		{
			name: "AcceptSignInStep: the fifth failed check across five pending sign-ins locks the sign-in of the factor and appends one entry",
			test: testSignInFifthLocks,
		},
		{
			name: "AcceptSignInStep: a locked factor refuses a good code with ErrLocked and appends one refusal entry",
			test: testSignInLockedGood,
		},
		{
			name: "AcceptSignInStep: a failed check while locked counts nothing and appends one refusal entry",
			test: testSignInFailWhileLocked,
		},
		{name: "AcceptSignInStep: the lock ends `stepup.TOTPLockDuration` after it began", test: testSignInLockEnd},
		{name: "AcceptSignInStep: a success sets the sign-in count to 0", test: testSignInSuccessResets},
		{
			name: "AcceptSignInStep: a step-up lock does not change the sign-in count and a sign-in lock does not change a step-up counter",
			test: testSignInIndependent,
		},
		{
			name: "AcceptSignInStep: a factor that the step-up failures disabled refuses the step with ErrDisabled and appends one refusal entry",
			test: testSignInDisabled,
		},
		{
			name: "AcceptSignInStep: an entry of another scope fails with audit.ErrInvalidEntry and changes nothing",
			test: testSignInForeignEntry,
		},
		{
			name: "AcceptStep: a reservation that is not found or is expired fails with ErrNotFound or ErrExpired and appends one refusal entry",
			test: testAcceptStepNotFoundExpired,
		},
		{
			name: "AcceptStep: a consumed reservation or a step that is not higher fails with ErrUsed and appends one refusal entry",
			test: testAcceptStepUsed,
		},
	}
}

func totpRefusalCases() []totpCase {
	return append(totpRefusalCoreCases(), totpRefusalEntryCases()...)
}

func totpRefusalCoreCases() []totpCase {
	return []totpCase{
		{
			name: "EnrollTOTP: a person that does not exist fails with ErrInvalid and appends one entry",
			test: testEnrollNoPerson,
		},
		{
			name: "BeginTOTPAttempt: a person ID that is not valid fails with ErrInvalid and appends one entry",
			test: testBeginBadID,
		},
		{
			name: "AcceptSignInStep: a person ID or a factor ID that is not valid fails with ErrInvalid and appends one refusal entry",
			test: testSignInBadID,
		},
		{
			name: "FailSignInStep: a person ID or a factor ID that is not valid fails with ErrInvalid and appends one refusal entry",
			test: testFailBadID,
		},
		{
			name: "AcceptStep: a refusal entry of another scope fails with audit.ErrInvalidEntry, does not consume the reservation and appends no entry",
			test: testAcceptForeignRefusal,
		},
		{
			name: "RemoveTOTP: a remove deletes the active factor, ends the pending one and adds 1 to the session generation",
			test: testRemove,
		},
		{
			name: "RemoveTOTP: a remove of another factor, of a pending one or of another person fails with ErrNotFound",
			test: testRemoveOther,
		},
		{
			name: "RemoveTOTP: a remove that expects another session generation changes nothing and appends no entry",
			test: testRemoveOtherGeneration,
		},
		{
			name: "RemoveTOTP: an ID that is not valid fails with ErrInvalid and appends one entry",
			test: testRemoveBadID,
		},
		{
			name: "ResetTOTP: a person ID that is not valid fails with ErrInvalid and appends one entry",
			test: testResetBadID,
		},
	}
}

func totpRefusalEntryCases() []totpCase {
	return []totpCase{
		{
			name: "AcceptStep: a copy of a live reservation with a changed count, time, expiry or factor ID fails with ErrNotFound and does not consume the reservation",
			test: testAcceptChangedCopy,
		},
		{
			name: "AcceptSignInStep: a person ID or a factor ID that is not valid, with an entry of another scope, fails with audit.ErrInvalidEntry and appends no entry",
			test: testSignInBadIDForeign,
		},
		{
			name: "FailSignInStep: a refusal or a lockout entry of another scope fails with audit.ErrInvalidEntry, counts nothing and appends no entry",
			test: testFailForeignEntry,
		},
		{
			name: "FailSignInStep: a person ID or a factor ID that is not valid, with an entry of another scope, fails with audit.ErrInvalidEntry and appends no entry",
			test: testFailBadIDForeign,
		},
		{
			name: "AcceptStep: a reservation with a person ID or a factor ID that is not valid, with a refusal entry of another scope, fails with audit.ErrInvalidEntry and appends no entry",
			test: testAcceptBadIDForeign,
		},
		{
			name: "FailSignInStep: a lockout entry whose append fails rolls back the count and the lock and returns the error",
			test: testFailAppendFails,
		},
		{
			name: "FailSignInStep: a wrong code appends one refusal entry, and the failure that locks appends the lockout entry too",
			test: testSignInWrongCodeEntry,
		},
		{
			name: "EnrollTOTP: a principal that is not a person or does not exist fails with ErrInvalid, stores nothing and appends one denial entry",
			test: testEnrollNotPerson,
		},
		{
			name: "EnrollTOTP: an entry of another scope, as the success entry or as the refusal entry, fails with audit.ErrInvalidEntry, stores no factor and appends no entry",
			test: testEnrollForeignEntries,
		},
	}
}

func allTOTPCaseNames() []string {
	cases := append(append([]totpCase{}, totpFactorCases()...), totpAttemptCases()...)
	names := make([]string, 0, len(cases))
	for _, c := range cases {
		names = append(names, c.name)
	}
	return names
}

// TOTPCaseNames returns the names of the TOTP suite, in the order of the run.
func TOTPCaseNames() []string { return allTOTPCaseNames() }

// RunTOTP runs every TOTP case against the stores that newStore returns.
func RunTOTP(t *testing.T, newStore TOTPFactory) {
	t.Helper()
	for _, c := range append(append([]totpCase{}, totpFactorCases()...), totpAttemptCases()...) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if newStore == nil {
				t.Fatal("stepuptest.RunTOTP needs a store factory")
			}
			c.test(t, newStore(t))
		})
	}
}

// CheckTOTPCase runs the one TOTP case named name, for a store that keeps all
// in memory. The case runs in a synctest bubble: a timer of the store ends only
// when each other call waits too. So a store that waits between a check and its
// write always meets the other calls of a race, also on a busy computer.
func CheckTOTPCase(t *testing.T, name string, newStore TOTPFactory) {
	t.Helper()
	if newStore == nil {
		t.Fatal("stepuptest.CheckTOTPCase needs a store factory")
	}
	for _, c := range append(append([]totpCase{}, totpFactorCases()...), totpAttemptCases()...) {
		if c.name != name {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				c.test(t, newStore(t))
			})
		})
		return
	}
	t.Fatalf("stepuptest: no TOTP case named %q", name)
}

func totpAt(n int) time.Time {
	return time.Date(2026, 6, 1, 12, 0, n, 0, time.UTC)
}

func serverEntry(object string, when time.Time) audit.Entry {
	var e audit.Entry
	e.Subject = "prn-admin"
	e.Channel = audit.ChannelStartup
	e.Kind = audit.KindSecurity
	e.Action = "mfa:enroll-totp"
	e.Object = object
	e.Outcome = audit.OutcomeDenied
	e.Namespace = audit.ServerScope
	e.At = when
	return e
}

func serverSuccessEntry(object string, when time.Time) audit.Entry {
	e := serverEntry(object, when)
	e.Outcome = audit.OutcomeSuccess
	return e
}

func mustTOTPPrincipal(t *testing.T, s TOTPStore, p principal.Principal) {
	t.Helper()
	var e audit.Entry
	e.Subject = "prn-creator"
	e.Channel = audit.ChannelStartup
	e.Kind = audit.KindChange
	e.Action = "principal:create"
	e.Object = p.ID
	e.Outcome = audit.OutcomeSuccess
	e.Namespace = audit.ServerScope
	e.At = totpAt(0)
	if err := s.CreatePrincipal(t.Context(), p, e); err != nil {
		t.Fatalf("create principal %s: %v", p.ID, err)
	}
}

func totpPrincipalOf(id, subject string, kind principal.Kind) principal.Principal {
	var p principal.Principal
	p.ID = id
	p.Subject = subject
	p.Kind = kind
	p.DisplayName = subject
	p.Source = principal.SourceLocal
	p.CreatedAt = totpAt(0)
	p.UpdatedAt = totpAt(0)
	return p
}

func wantTOTPEntries(t *testing.T, s audit.Store, object string, want int) []audit.Entry {
	t.Helper()
	var page audit.Page
	page.Size = auditPageSize
	listing, err := s.List(t.Context(), audit.ServerScope, page)
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}
	got := make([]audit.Entry, 0, want)
	for i := range listing.Entries {
		if listing.Entries[i].Object == object {
			got = append(got, listing.Entries[i])
		}
	}
	if len(got) != want {
		t.Fatalf("entries about %s = %d, want %d", object, len(got), want)
	}
	return got
}

// testEnrollNotPerson proves that EnrollTOTP for a principal that is not a
// person, or that does not exist, is refused with stepup.ErrInvalid wrapped
// with principal.ErrNotFound, stores no factor and appends one denial entry.
func testEnrollNotPerson(t *testing.T, s TOTPStore) {
	t.Helper()
	mustTOTPPrincipal(t, s, totpPrincipalOf("prn-svc", "service-1", principal.KindService))
	mustTOTPPrincipal(t, s, totpPrincipalOf("prn-agent", principal.AgentSubject, principal.KindAgent))

	for i, id := range []string{"prn-svc", "prn-agent", "prn-missing"} {
		object := "totp:refuse-enroll-" + strconv.Itoa(i)
		var f stepup.TOTP
		f.ID = "tot-refuse-" + strconv.Itoa(i)
		f.PersonID = id
		f.Sealed = []byte{1, 2, 3}
		f.Pending = true
		f.PendingUntil = totpAt(pendingUntilSecond)
		err := s.EnrollTOTP(
			t.Context(),
			f,
			serverSuccessEntry(object, totpAt(entrySecond)),
			serverEntry(object, totpAt(entrySecond)),
		)
		if !errors.Is(err, stepup.ErrInvalid) || !errors.Is(err, principal.ErrNotFound) {
			t.Fatalf("enroll for %s: err = %v, want ErrInvalid wrapped with principal.ErrNotFound", id, err)
		}
		got := wantTOTPEntries(t, s, object, 1)
		if got[0].Outcome != audit.OutcomeDenied {
			t.Fatalf("entry outcome = %s, want denied", got[0].Outcome)
		}
		if _, err := s.TOTP(t.Context(), id); !errors.Is(err, stepup.ErrNotFound) {
			t.Fatalf("factor of %s after refusal: err = %v, want ErrNotFound", id, err)
		}
	}
}
