package stepuptest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// TOTPStore is every port that RunTOTP exercises: the TOTP port, the port
// that makes the persons of the cases, and the audit log. The factor rows
// reference the principals, so each case creates its persons first.
type TOTPStore interface {
	stepup.TOTPStore
	audit.Store
	principal.RecordStore
}

// TOTPFactory returns a fresh, empty store for one subtest of RunTOTP.
type TOTPFactory func(t *testing.T) TOTPStore

// Errors of CheckTOTPCase.
var (
	// ErrTOTPCaseFailed is the error of CheckTOTPCase for a case that fails.
	ErrTOTPCaseFailed = errors.New("TOTP case failed")
	// ErrNotTOTPCase is the error of CheckTOTPCase for a name that is not a
	// case.
	ErrNotTOTPCase = errors.New("not a TOTP case")
)

// The audit actions of the entries that the cases send.
const (
	actionEnroll  = "person:enroll-totp"
	actionConfirm = "person:confirm-totp"
	actionAttempt = "person:totp-attempt"
	actionLockout = "person:totp-lockout"
	actionReset   = "person:reset-totp"

	actionStepRefusal = "person:totp-step-refused"

	actionSignInLockout = "person:totp-sign-in-lockout"
	actionSignInRefusal = "person:totp-sign-in-refused"
)

// The names of the cases that RunTOTP adds to the names that moved from Run.
const (
	nameConfirm = "a confirm makes the pending factor active, deletes the earlier factor and appends one entry"
	nameReset   = "a reset deletes the active and the pending factor and appends one entry"

	nameSignInHigher   = "AcceptSignInStep: a higher step passes and sets the last step"
	nameSignInEqual    = "AcceptSignInStep: an equal or lower step fails with ErrUsed and appends one refusal entry"
	nameSignInInactive = "AcceptSignInStep: a factor that is not active fails with ErrNotFound and appends one " +
		"refusal entry"
	nameSignInFailInactive = "AcceptSignInStep: a failed check on a factor that is not active fails with ErrNotFound " +
		"and appends one refusal entry"
	nameSignInCounters = "AcceptSignInStep: the failure count, the lock and the disable stay as they were"
	nameSignInDisabled = "AcceptSignInStep: a factor that the step-up failures disabled refuses the step with " +
		"ErrDisabled and appends one refusal entry"
	nameSignInRace = "AcceptSignInStep: two calls at the same time with one step: one wins"

	nameSignInLocks = "AcceptSignInStep: the fifth failed check across five pending sign-ins locks the sign-in of " +
		"the factor and appends one entry"
	nameSignInLocked = "AcceptSignInStep: a locked factor refuses a good code with ErrLocked and appends one " +
		"refusal entry"
	nameSignInFailLocked = "AcceptSignInStep: a failed check while locked counts nothing and appends one refusal entry"
	nameSignInLockEnds   = "AcceptSignInStep: the lock ends TOTPLockDuration after it began"
	nameSignInReset      = "AcceptSignInStep: a success sets the sign-in count to 0"
	nameSignInApart      = "AcceptSignInStep: a step-up lock does not change the sign-in count and a sign-in lock " +
		"does not change a step-up counter"
	nameSignInEntries = "AcceptSignInStep: an entry of another scope fails with ErrInvalidEntry and changes nothing"

	nameAcceptMissing = "AcceptStep: a reservation that is not found or is expired fails with ErrNotFound or " +
		"ErrExpired and appends one refusal entry"
	nameAcceptUsed = "AcceptStep: a consumed reservation or a step that is not higher fails with ErrUsed and " +
		"appends one refusal entry"

	nameEnrollNoPerson  = "EnrollTOTP: a person that does not exist fails with ErrInvalid and appends one entry"
	nameEnrollNotPerson = "EnrollTOTP: a principal that is not a person fails with ErrInvalid, wrapped with " +
		"principal.ErrNotFound, and stores no factor"
	nameBeginBadID  = "BeginTOTPAttempt: a person ID that is not valid fails with ErrInvalid and appends one entry"
	nameSignInBadID = "AcceptSignInStep: a person ID or a factor ID that is not valid fails with ErrInvalid and " +
		"appends one refusal entry"
	nameSignInFailBadID = "FailSignInStep: a person ID or a factor ID that is not valid fails with ErrInvalid and " +
		"appends one refusal entry"
	nameAcceptOtherScope = "AcceptStep: a refusal entry of another scope fails with ErrInvalidEntry, does not consume " +
		"the reservation and appends no entry"
	nameResetBadID = "ResetTOTP: a person ID that is not valid fails with ErrInvalid and appends one entry"
	nameAcceptCopy = "AcceptStep: a copy of a live reservation with a changed count, time, expiry or factor ID fails " +
		"with ErrNotFound and does not consume the reservation"
)

const (
	totpOtherScope = "other-scope"
	totpBadPerson  = "prn bad"
	totpBadFactor  = "x-1"
	totpMissing    = "prn-totp-none"
	totpPerson     = "prn-totp-1"
	totpOther      = "prn-totp-2"
	totpFactor     = "tot-1"
	totpNext       = "tot-2"
	totpThird      = "tot-3"
	totpRacers     = 30
	totpFew        = 3
	totpPair       = 2
	totpLongAfter  = 24 * time.Hour
	totpYear       = 2026
	totpDay        = 25
	totpHour       = 12
	totpFirst      = int64(5)
	totpSecond     = int64(6)
	totpThirdStep  = int64(7)
	totpEarlier    = int64(4)
)

// failer reports a failure of a case and ends the case: it never returns.
type failer func(format string, args ...any)

// totpEnv is the store, the context and the failure function of one case.
// The context comes from a function, so that the value holds no context.
type totpEnv struct {
	ctx  func() context.Context
	s    TOTPStore
	fail failer
}

// totpCase is one case of RunTOTP.
type totpCase struct {
	check func(e *totpEnv)
	name  string
}

// totpCases returns the cases of RunTOTP, in the order of the run.
func totpCases() []totpCase {
	return append(totpFactorCases(), totpAttemptCases()...)
}

// totpFactorCases returns the cases of the factor and of the accept of a
// reservation.
func totpFactorCases() []totpCase {
	return []totpCase{
		{
			name:  "an enrolled factor is pending and stores and returns the sealed bytes unchanged",
			check: checkEnrollSealed,
		},
		{
			name:  "an enroll with an empty field or a factor that is not pending fails with ErrInvalid",
			check: checkEnrollInvalid,
		},
		{
			name:  "an enroll with a factor ID that is in use fails with ErrInvalid and changes nothing",
			check: checkEnrollUsedID,
		},
		{name: "a pending factor does not replace the active factor", check: checkPendingKeepsActive},
		{name: nameConfirm, check: checkConfirm},
		{name: "a confirm after the pending expiry fails with ErrExpired", check: checkConfirmExpired},
		{name: "a confirm with no pending factor fails with ErrNotFound", check: checkConfirmMissing},
		{name: "a person with no active factor is ErrNotFound", check: checkNoActive},
		{name: "an accepted step cannot be accepted again", check: checkStepOnce},
		{name: "a begun attempt records a reservation with an ID and an expiry", check: checkBeginRecords},
		{
			name: "an accept with a fabricated reservation, or one whose person, factor, count or times differ from " +
				"the record, fails with ErrNotFound and changes nothing",
			check: checkAcceptFabricated,
		},
		{
			name:  "an accept of a consumed reservation fails with ErrUsed, also with a higher step, and changes nothing",
			check: checkAcceptConsumed,
		},
		{
			name:  "an accept after the expiry of the reservation fails with ErrExpired and changes nothing",
			check: checkAcceptExpired,
		},
		{
			name: "an accept with a step that is not higher consumes the reservation, keeps the failure count and a " +
				"retry fails",
			check: checkAcceptNotHigher,
		},
		{
			name:  "a valid reservation still passes after a lock or a disable that the same attempt set",
			check: checkReservationAfterOwnLock,
		},
		{
			name:  "a valid reservation still passes after a lock or a disable that a concurrent attempt set",
			check: checkReservationAfterOtherLock,
		},
		{
			name:  "disabled factor with a stale reservation",
			check: checkDisabledStaleReservation,
		},
		{
			name:  "a reset or a new active factor ends the reservations of the earlier factor",
			check: checkReservationsEnd,
		},
		{name: "an earlier step than the last accepted step fails with ErrUsed", check: checkEarlierStep},
		{name: "two accepts at the same time with one step: one wins", check: checkAcceptRace},
	}
}

// totpAttemptCases returns the cases of the attempts, the limits, the reset
// and the sign-in step.
func totpAttemptCases() []totpCase {
	return []totpCase{
		{name: "each begun attempt counts as a failure and appends its entry", check: checkAttemptCounts},
		{
			name:  "an attempt with a lockout entry of another scope fails with ErrInvalidEntry and counts nothing",
			check: checkAttemptOtherScopeLockout,
		},
		{name: "wrong codes in a row lock the factor until the lockout ends", check: checkLocks},
		{name: "the attempt at the lock limit accepts a good code", check: checkAttemptAtLockLimit},
		{name: "an attempt after the lock limit fails with ErrLocked and counts nothing", check: checkAttemptAfterLock},
		{name: "wrong codes up to the upper limit disable the factor", check: checkDisables},
		{name: "the attempt at the upper limit accepts a good code", check: checkAttemptAtUpperLimit},
		{
			name:  "an attempt after the upper limit fails with ErrDisabled and counts nothing",
			check: checkAttemptAfterDisable,
		},
		{name: "concurrent attempts never pass the lock limit or the upper limit", check: checkAttemptRace},
		{name: "a good code sets the failure count to 0", check: checkGoodCodeResets},
		{name: "an accept after a reset or a new active factor fails with ErrNotFound", check: checkAcceptAfterReplace},
		{name: nameReset, check: checkReset},
		{name: nameSignInHigher, check: checkSignInHigher},
		{name: nameSignInEqual, check: checkSignInEqual},
		{name: nameSignInInactive, check: checkSignInInactive},
		{name: nameSignInFailInactive, check: checkSignInFailInactive},
		{name: nameSignInCounters, check: checkSignInCounters},
		{name: nameSignInRace, check: checkSignInRace},
		{name: nameSignInLocks, check: checkSignInLocks},
		{name: nameSignInLocked, check: checkSignInLocked},
		{name: nameSignInFailLocked, check: checkSignInFailWhileLocked},
		{name: nameSignInLockEnds, check: checkSignInLockEnds},
		{name: nameSignInReset, check: checkSignInReset},
		{name: nameSignInApart, check: checkSignInApart},
		{name: nameSignInDisabled, check: checkSignInDisabled},
		{name: nameSignInEntries, check: checkSignInEntries},
		{name: nameAcceptMissing, check: checkAcceptMissingEntries},
		{name: nameAcceptUsed, check: checkAcceptUsedEntries},
		{name: nameEnrollNoPerson, check: checkEnrollNoPerson},
		{name: nameEnrollNotPerson, check: testEnrollNotPerson},
		{name: nameBeginBadID, check: checkBeginBadID},
		{name: nameSignInBadID, check: checkSignInBadID},
		{name: nameSignInFailBadID, check: checkSignInFailBadID},
		{name: nameAcceptOtherScope, check: checkAcceptOtherScope},
		{name: nameResetBadID, check: checkResetBadID},
		{name: nameAcceptCopy, check: checkAcceptCopy},
	}
}

// TOTPCaseNames returns the names of the cases of RunTOTP, in the order of
// the run.
func TOTPCaseNames() []string {
	cases := totpCases()
	names := make([]string, 0, len(cases))

	for _, c := range cases {
		names = append(names, c.name)
	}

	return names
}

// RunTOTP runs every case of the TOTP port against the stores that newStore
// returns. It needs no step-up credential, so a store that holds the TOTP
// port, the audit log and the principals runs it.
func RunTOTP(t *testing.T, newStore TOTPFactory) {
	t.Helper()

	if newStore == nil {
		t.Fatal("stepuptest.RunTOTP needs a store factory")
	}

	for _, c := range totpCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			e := newTOTPEnv(t.Context(), newStore(t), t.Fatalf)
			c.check(e)
		})
	}
}

// totpStop is the panic value that ends a case at its first failure.
type totpStop struct{}

// CheckTOTPCase runs the case named name against s and returns its first
// failure, wrapped in ErrTOTPCaseFailed, or nil when it passes. It returns
// ErrNotTOTPCase for a name that is not a case. A test of the suite uses it
// to show that a case fails against a store that breaks its rule.
func CheckTOTPCase(ctx context.Context, s TOTPStore, name string) error {
	for _, c := range totpCases() {
		if c.name == name {
			return runRecordedTOTP(ctx, s, c)
		}
	}

	return fmt.Errorf("%w: %q", ErrNotTOTPCase, name)
}

// runRecordedTOTP runs the case c and turns its first failure into an error.
func runRecordedTOTP(ctx context.Context, s TOTPStore, c totpCase) (err error) {
	var msg string

	fail := func(format string, args ...any) {
		msg = fmt.Sprintf(format, args...)

		panic(totpStop{})
	}

	defer func() {
		v := recover()
		if v == nil {
			return
		}

		if _, ok := v.(totpStop); !ok {
			panic(v)
		}

		err = fmt.Errorf("%w: %s", ErrTOTPCaseFailed, msg)
	}()

	c.check(newTOTPEnv(ctx, s, fail))

	return nil
}

// newTOTPEnv makes the two persons of the cases.
func newTOTPEnv(ctx context.Context, s TOTPStore, fail failer) *totpEnv {
	e := &totpEnv{ctx: func() context.Context { return ctx }, s: s, fail: fail}

	for i, id := range []string{totpPerson, totpOther} {
		p := principal.Principal{
			CreatedAt:   totpNow(),
			UpdatedAt:   totpNow(),
			DisabledAt:  time.Time{},
			ID:          id,
			Subject:     fmt.Sprintf("person-totp-%d", i+1),
			DisplayName: "Name of " + id,
			Kind:        principal.KindPerson,
			Source:      principal.SourceLocal,
			Namespace:   "",
			GroupCount:  0,
			BreakGlass:  false,
		}

		if err := s.CreatePrincipal(ctx, p, totpEntry(totpNow(), "person:create", principal.Ref(id))); err != nil {
			fail("create the person %s: %v", id, err)
		}
	}

	return e
}

// totpNow returns the time of the cases.
func totpNow() time.Time {
	return time.Date(totpYear, time.November, totpDay, totpHour, 0, 0, 0, time.UTC)
}

// totpEntry returns a valid audit entry of the action about the object.
func totpEntry(at time.Time, action, object string) audit.Entry {
	return audit.Entry{
		At:            at,
		Namespace:     audit.ServerScope,
		Subject:       totpPerson,
		IDPSubject:    "",
		TokenID:       "",
		Action:        action,
		Object:        object,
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

// entry returns a valid entry of the action about the factor id.
func (e *totpEnv) entry(at time.Time, action, id string) audit.Entry {
	return totpEntry(at, action, "totp:"+id)
}

// factorOf returns a pending factor of the person with the sealed bytes of
// its ID.
func factorOf(personID, id string, until time.Time) stepup.TOTP {
	return stepup.TOTP{
		ID:           id,
		PersonID:     personID,
		Sealed:       []byte("sealed-" + id + "\x00\xff"),
		Pending:      true,
		PendingUntil: until,
		LastStep:     0,
		Failures:     0,
		LockedUntil:  time.Time{},
		Disabled:     false,

		SignInFailures:    0,
		SignInLockedUntil: time.Time{},
	}
}

// enroll stores the pending factor id of the person, with a wait of one hour.
func (e *totpEnv) enroll(personID, id string) {
	at := totpNow()

	err := e.s.EnrollTOTP(e.ctx(), factorOf(personID, id, at.Add(time.Hour)), e.entry(at, actionEnroll, id))
	if err != nil {
		e.fail("enroll %s: %v", id, err)
	}
}

// confirm makes the pending factor id of the person active.
func (e *totpEnv) confirm(personID, id string) {
	at := totpNow()

	if err := e.s.ConfirmTOTP(e.ctx(), personID, id, at, e.entry(at, actionConfirm, id)); err != nil {
		e.fail("confirm %s: %v", id, err)
	}
}

// active makes the factor id of the person active.
func (e *totpEnv) active(personID, id string) {
	e.enroll(personID, id)
	e.confirm(personID, id)
}

// factor reads the active factor of the main person.
func (e *totpEnv) factor() stepup.TOTP {
	f, err := e.s.TOTP(e.ctx(), totpPerson)
	if err != nil {
		e.fail("read the active factor: %v", err)
	}

	return f
}

// begin sends one attempt of the main person at the time at.
func (e *totpEnv) begin(at time.Time) (stepup.Attempt, error) {
	return e.s.BeginTOTPAttempt(e.ctx(), totpPerson, at, e.entry(at, actionAttempt, totpFactor),
		e.entry(at, actionLockout, totpFactor))
}

// mustBegin sends one attempt that must pass.
func (e *totpEnv) mustBegin(at time.Time) stepup.Attempt {
	a, err := e.begin(at)
	if err != nil {
		e.fail("begin an attempt at %s: %v", at.Format(time.RFC3339), err)
	}

	return a
}

// signIn sends a sign-in step of the main person for the factor id.
func (e *totpEnv) signIn(id string, step int64) error {
	return e.signInAt(id, step, totpNow())
}

// signInAt sends a sign-in step of the main person for the factor id at the
// time at.
func (e *totpEnv) signInAt(id string, step int64, at time.Time) error {
	st := stepup.SignInStep{At: at, PersonID: totpPerson, TOTPID: id, Step: step}

	return e.s.AcceptSignInStep(e.ctx(), st, e.entry(at, actionSignInRefusal, id))
}

// failSignIn sends one failed sign-in check of the main person at the time at.
func (e *totpEnv) failSignIn(at time.Time) error {
	return e.s.FailSignInStep(e.ctx(), signInFailure(at), e.entry(at, actionSignInLockout, totpFactor),
		e.entry(at, actionSignInRefusal, totpFactor))
}

// signInFailure is a failed sign-in check of the main person on the main
// factor at the time at.
func signInFailure(at time.Time) stepup.SignInFailure {
	return stepup.SignInFailure{At: at, PersonID: totpPerson, TOTPID: totpFactor}
}

// lockSignIn sends the failed checks that lock the sign-in at the time at.
func (e *totpEnv) lockSignIn(at time.Time) {
	for range stepup.TOTPSignInMaxFailures {
		e.wantNoErr("a failed sign-in check", e.failSignIn(at))
	}
}

// wantSignIn fails the case unless the active factor has the sign-in count and
// the end of the sign-in lock.
func (e *totpEnv) wantSignIn(what string, failures int, until time.Time) {
	f := e.factor()
	if f.SignInFailures != failures || !f.SignInLockedUntil.Equal(until) {
		e.fail("%s: the sign-in count is %d and the lock ends %s; want %d and %s", what, f.SignInFailures,
			f.SignInLockedUntil, failures, until)
	}
}

// want fails the case unless err is the error want. A nil want means no
// error.
func (e *totpEnv) want(what string, err, want error) {
	if want == nil && err == nil {
		return
	}

	if want == nil || !errors.Is(err, want) {
		e.fail("%s: got %v, want %v", what, err, want)
	}
}

// disableState is the disable of a factor that a case expects.
type disableState bool

// wantFactor fails the case unless the active factor has the last step, the
// failure count and the disable.
func (e *totpEnv) wantFactor(what string, step int64, failures int, disabled disableState) stepup.TOTP {
	f := e.factor()
	if f.LastStep != step || f.Failures != failures || f.Disabled != bool(disabled) {
		e.fail("%s: the factor has step %d, failures %d, disabled %t; want %d, %d, %t",
			what, f.LastStep, f.Failures, f.Disabled, step, failures, disabled)
	}

	return f
}

// count returns the count of entries of the action.
func (e *totpEnv) count(action string) int {
	listing, err := e.s.List(e.ctx(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		e.fail("list the entries: %v", err)
	}

	n := 0

	for i := range listing.Entries {
		if listing.Entries[i].Action == action {
			n++
		}
	}

	return n
}

// wantCount fails the case unless the log holds n entries of the action.
func (e *totpEnv) wantCount(action string, n int) {
	if got := e.count(action); got != n {
		e.fail("entries of %s = %d, want %d", action, got, n)
	}
}

// driveTo sends wrong codes of the main person from the first until the count
// is n. It sends each at the time that follows the lock of the one before. It
// returns the last attempt and the time that the next attempt takes.
func (e *totpEnv) driveTo(n int) (stepup.Attempt, time.Time) {
	return e.driveFrom(0, totpNow(), n)
}

// driveFrom sends wrong codes of the main person from the count start, at the
// time at, until the count is n.
func (e *totpEnv) driveFrom(start int, at time.Time, n int) (stepup.Attempt, time.Time) {
	var last stepup.Attempt

	for i := start + 1; i <= n; i++ {
		last = e.mustBegin(at)

		if last.Count != i {
			e.fail("attempt %d has the count %d", i, last.Count)
		}

		if i%stepup.TOTPLockLimit == 0 {
			at = at.Add(stepup.TOTPLockDuration)
		}
	}

	return last, at
}

func checkEnrollSealed(e *totpEnv) {
	e.enroll(totpPerson, totpFactor)

	_, err := e.s.TOTP(e.ctx(), totpPerson)
	e.want("a pending factor is not active", err, stepup.ErrNotFound)

	e.confirm(totpPerson, totpFactor)

	f := e.factor()
	sealed := "sealed-" + totpFactor + "\x00\xff"

	if f.ID != totpFactor || f.PersonID != totpPerson || f.Pending || string(f.Sealed) != sealed {
		e.fail("the factor reads back as %+v", f)
	}

	e.wantCount(actionEnroll, 1)
}

func checkEnrollInvalid(e *totpEnv) {
	at := totpNow()
	good := factorOf(totpPerson, totpFactor, at.Add(time.Hour))

	cases := []struct {
		change func(f *stepup.TOTP)
		name   string
	}{
		{name: "an empty ID", change: func(f *stepup.TOTP) { f.ID = "" }},
		{name: "an empty person", change: func(f *stepup.TOTP) { f.PersonID = "" }},
		{name: "an empty secret", change: func(f *stepup.TOTP) { f.Sealed = nil }},
		{name: "a factor not pending", change: func(f *stepup.TOTP) { f.Pending = false }},
		{name: "an ID with no prefix", change: func(f *stepup.TOTP) { f.ID = "x-1" }},
	}

	for _, c := range cases {
		f := good
		c.change(&f)

		err := e.s.EnrollTOTP(e.ctx(), f, e.entry(at, actionEnroll, totpFactor))
		e.want("an enroll with "+c.name, err, stepup.ErrInvalid)
	}

	// Each refusal commits its denial entry, and nothing else.
	e.wantCount(actionEnroll, len(cases))

	_, err := e.s.TOTP(e.ctx(), totpPerson)
	e.want("a read after the refused enrolls", err, stepup.ErrNotFound)

	e.confirmErr(totpFactor, stepup.ErrNotFound)
}

// checkEnrollUsedID enrolls the ID of the active factor again, for the same
// person and for another person. The delete of the pending factor at an
// enroll does not touch an active factor, so only the store's refusal of a
// used ID keeps the active factor. A pending factor of the person exists
// first: a refused enroll must not delete it.
func checkEnrollUsedID(e *totpEnv) {
	e.active(totpPerson, totpFactor)
	e.enroll(totpPerson, totpNext)

	at := totpNow()

	for _, personID := range []string{totpPerson, totpOther} {
		f := factorOf(personID, totpFactor, at.Add(time.Hour))
		f.Sealed = []byte("sealed-other")

		err := e.s.EnrollTOTP(e.ctx(), f, e.entry(at, actionEnroll, totpFactor))
		e.want("an enroll of a used ID for "+personID, err, stepup.ErrInvalid)
	}

	// The ID of the pending factor of the person is in use too: an enroll
	// replaces that factor only with a new ID.
	again := factorOf(totpPerson, totpNext, at.Add(time.Hour))
	again.Sealed = []byte("sealed-again")

	err := e.s.EnrollTOTP(e.ctx(), again, e.entry(at, actionEnroll, totpNext))
	e.want("an enroll of the ID of the pending factor", err, stepup.ErrInvalid)

	// The two enrolls above and the three refused enrolls each have an entry.
	e.wantCount(actionEnroll, totpPair+totpPair+1)

	f := e.factor()
	sealed := "sealed-" + totpFactor + "\x00\xff"

	if f.ID != totpFactor || f.PersonID != totpPerson || f.Pending || string(f.Sealed) != sealed {
		e.fail("the active factor reads back as %+v after the refused enrolls", f)
	}

	_, err = e.s.TOTP(e.ctx(), totpOther)
	e.want("a read of the other person after the refused enroll", err, stepup.ErrNotFound)

	err = e.s.ConfirmTOTP(e.ctx(), totpOther, totpFactor, at, e.entry(at, actionConfirm, totpFactor))
	e.want("a confirm of the used ID by the other person", err, stepup.ErrNotFound)

	// The pending factor of the person survived the refused enrolls.
	e.confirm(totpPerson, totpNext)

	if f := e.factor(); f.ID != totpNext {
		e.fail("the active factor is %s after the confirm of the pending factor, want %s", f.ID, totpNext)
	}

	// Enrolls of one new ID at the same time: one wins, and each refused
	// enroll commits its denial entry.
	before := e.count(actionEnroll)
	errs := runAll(totpRacers, func(int) error {
		racer := factorOf(totpOther, totpThird, at.Add(time.Hour))

		return e.s.EnrollTOTP(e.ctx(), racer, e.entry(at, actionEnroll, totpThird))
	})

	if o := tallyTOTP(errs, stepup.ErrInvalid); o.passed != 1 || o.refused != totpRacers-1 {
		e.fail("enrolls of one ID at the same time: %+v (%v), want 1 passed and %d refused", o, errs, totpRacers-1)
	}

	e.wantCount(actionEnroll, before+totpRacers)
}

// confirmErr fails the case unless a confirm of the factor id returns want.
func (e *totpEnv) confirmErr(id string, want error) {
	at := totpNow()
	err := e.s.ConfirmTOTP(e.ctx(), totpPerson, id, at, e.entry(at, actionConfirm, id))
	e.want("a confirm of "+id, err, want)
}

func checkPendingKeepsActive(e *totpEnv) {
	e.active(totpPerson, totpFactor)
	e.enroll(totpPerson, totpNext)

	if f := e.factor(); f.ID != totpFactor {
		e.fail("the active factor is %s after an enroll, want %s", f.ID, totpFactor)
	}

	// A new enroll replaces the pending factor that came before.
	e.enroll(totpPerson, totpThird)
	e.confirmErr(totpNext, stepup.ErrNotFound)
	e.confirm(totpPerson, totpThird)

	if f := e.factor(); f.ID != totpThird {
		e.fail("the active factor is %s after the confirm, want %s", f.ID, totpThird)
	}
}

func checkConfirm(e *totpEnv) {
	e.active(totpPerson, totpFactor)
	e.wantNoErr("a first step", e.signIn(totpFactor, totpFirst))
	e.wantCount(actionConfirm, 1)

	e.enroll(totpPerson, totpNext)
	e.confirm(totpPerson, totpNext)

	f := e.wantFactor("the new factor", 0, 0, false)
	if f.ID != totpNext {
		e.fail("the active factor is %s, want %s", f.ID, totpNext)
	}

	e.want("a step on the earlier factor", e.signIn(totpFactor, totpSecond), stepup.ErrNotFound)
	e.wantCount(actionConfirm, totpPair)
}

// wantNoErr fails the case unless err is nil.
func (e *totpEnv) wantNoErr(what string, err error) {
	e.want(what, err, nil)
}

func checkConfirmExpired(e *totpEnv) {
	e.enroll(totpPerson, totpFactor)

	at := totpNow().Add(time.Hour).Add(time.Second)
	err := e.s.ConfirmTOTP(e.ctx(), totpPerson, totpFactor, at, e.entry(at, actionConfirm, totpFactor))
	e.want("a confirm after the wait", err, stepup.ErrExpired)

	_, err = e.s.TOTP(e.ctx(), totpPerson)
	e.want("a read after the refused confirm", err, stepup.ErrNotFound)

	// The refusal commits its denial entry.
	e.wantCount(actionConfirm, 1)
}

func checkConfirmMissing(e *totpEnv) {
	e.confirmErr(totpFactor, stepup.ErrNotFound)

	e.enroll(totpOther, totpNext)
	e.confirmErr(totpNext, stepup.ErrNotFound)

	e.active(totpPerson, totpFactor)
	e.confirmErr(totpFactor, stepup.ErrNotFound)

	// The one confirm and the three refused confirms each have an entry.
	e.wantCount(actionConfirm, totpPair+totpPair)
}

func checkNoActive(e *totpEnv) {
	_, err := e.s.TOTP(e.ctx(), totpPerson)
	e.want("a person with no factor", err, stepup.ErrNotFound)

	// An attempt with no active factor fails with ErrNotFound, counts
	// nothing and appends its entry.
	_, err = e.begin(totpNow())
	e.want("an attempt of a person with no factor", err, stepup.ErrNotFound)
	e.wantCount(actionAttempt, 1)

	e.enroll(totpPerson, totpFactor)

	_, err = e.s.TOTP(e.ctx(), totpPerson)
	e.want("a person with a pending factor only", err, stepup.ErrNotFound)

	_, err = e.begin(totpNow())
	e.want("an attempt of a person with a pending factor only", err, stepup.ErrNotFound)
	e.wantCount(actionAttempt, 1+1)
	e.wantCount(actionLockout, 0)
}

// accept sends the reservation a with the step at the time of a.
func (e *totpEnv) accept(a stepup.Attempt, step int64) error {
	return e.acceptAt(a, step, a.At)
}

// acceptAt sends the reservation a with the step at the time at, and the
// refusal entry of the step.
func (e *totpEnv) acceptAt(a stepup.Attempt, step int64, at time.Time) error {
	return e.s.AcceptStep(e.ctx(), a, step, at, e.entry(at, actionStepRefusal, a.TOTPID))
}

func checkStepOnce(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	e.wantNoErr("a first accept", e.accept(e.mustBegin(totpNow()), totpFirst))
	e.want("a second accept of the step", e.accept(e.mustBegin(totpNow()), totpFirst), stepup.ErrUsed)
}

func checkBeginRecords(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()
	a := e.mustBegin(at)

	if !strings.HasPrefix(a.ID, "tra-") || a.PersonID != totpPerson || a.TOTPID != totpFactor || a.Count != 1 ||
		!a.At.Equal(at) || !a.ExpiresAt.Equal(at.Add(stepup.ReservationTTL)) {
		e.fail("the reservation is %+v", a)
	}

	e.wantCount(actionAttempt, 1)
	e.wantFactor("the factor after one attempt", 0, 1, false)
}

func checkAcceptFabricated(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	a := e.mustBegin(totpNow())

	forged := map[string]func(a *stepup.Attempt){
		"an ID that the store did not make": func(a *stepup.Attempt) { a.ID = "tra-fabricated" },
		"another person":                    func(a *stepup.Attempt) { a.PersonID = totpOther },
		"another factor":                    func(a *stepup.Attempt) { a.TOTPID = totpNext },
		"a lower count":                     func(a *stepup.Attempt) { a.Count = 0 },
		"another time":                      func(a *stepup.Attempt) { a.At = a.At.Add(time.Second) },
		"a longer life":                     func(a *stepup.Attempt) { a.ExpiresAt = a.ExpiresAt.Add(time.Hour) },
	}

	for name, change := range forged {
		f := a
		change(&f)

		e.want("an accept with "+name, e.accept(f, totpFirst), stepup.ErrNotFound)
		e.wantFactor("the factor after "+name, 0, 1, false)
	}

	// Each refusal appended its entry.
	e.wantCount(actionStepRefusal, len(forged))

	e.wantNoErr("the real reservation", e.accept(a, totpFirst))
	e.wantCount(actionStepRefusal, len(forged))
}

func checkAcceptConsumed(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	a := e.mustBegin(totpNow())

	e.wantNoErr("a first accept", e.accept(a, totpFirst))
	e.wantCount(actionStepRefusal, 0)
	e.want("a second accept with a higher step", e.accept(a, totpSecond), stepup.ErrUsed)
	e.wantFactor("the factor after the second accept", totpFirst, 0, false)
	e.wantCount(actionStepRefusal, 1)
}

func checkAcceptExpired(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	a := e.mustBegin(totpNow())

	err := e.acceptAt(a, totpFirst, a.ExpiresAt)
	e.want("an accept at the expiry", err, stepup.ErrExpired)
	e.wantFactor("the factor after the late accept", 0, 1, false)
	e.wantCount(actionStepRefusal, 1)

	// The refusal did not consume the reservation.
	e.wantNoErr("an accept before the expiry", e.acceptAt(a, totpFirst, a.At.Add(time.Second)))
	e.wantCount(actionStepRefusal, 1)
}

func checkAcceptNotHigher(e *totpEnv) {
	e.active(totpPerson, totpFactor)
	e.wantNoErr("a sign-in step", e.signIn(totpFactor, totpFirst))

	a := e.mustBegin(totpNow())

	e.want("an accept of the same step", e.accept(a, totpFirst), stepup.ErrUsed)
	e.wantFactor("the factor after the refused step", totpFirst, 1, false)

	// The entry of the refusal commits with the consumed reservation.
	e.wantCount(actionStepRefusal, 1)
	e.want("a retry with a higher step", e.accept(a, totpSecond), stepup.ErrUsed)
	e.wantFactor("the factor after the retry", totpFirst, 1, false)
	e.wantCount(actionStepRefusal, 1+1)
}

// wantRefusal fails the case unless the accept returns want and appends
// exactly one refusal entry.
func (e *totpEnv) wantRefusal(what string, accept func() error, want error) {
	before := e.count(actionStepRefusal)

	e.want(what, accept(), want)

	if got := e.count(actionStepRefusal); got != before+1 {
		e.fail("%s: entries of %s = %d, want %d", what, actionStepRefusal, got, before+1)
	}
}

func checkAcceptMissingEntries(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	a := e.mustBegin(totpNow())
	fabricated := a
	fabricated.ID = "tra-fabricated"

	e.wantRefusal("an accept of a reservation that is not found",
		func() error { return e.accept(fabricated, totpFirst) }, stepup.ErrNotFound)
	e.wantRefusal("an accept at the expiry",
		func() error { return e.acceptAt(a, totpFirst, a.ExpiresAt) }, stepup.ErrExpired)
	e.wantFactor("the factor after the refusals", 0, 1, false)
}

func checkAcceptUsedEntries(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	a := e.mustBegin(totpNow())
	e.wantNoErr("a first accept", e.accept(a, totpFirst))
	e.wantCount(actionStepRefusal, 0)

	e.wantRefusal("an accept of the consumed reservation",
		func() error { return e.accept(a, totpSecond) }, stepup.ErrUsed)

	b := e.mustBegin(totpNow())
	e.wantRefusal("an accept of a step that is not higher",
		func() error { return e.accept(b, totpFirst) }, stepup.ErrUsed)
	e.wantFactor("the factor after the refusals", totpFirst, 1, false)
}

func checkReservationAfterOwnLock(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	last, _ := e.driveTo(stepup.TOTPLockLimit)

	if f := e.factor(); f.LockedUntil.IsZero() {
		e.fail("the factor is not locked after %d attempts", stepup.TOTPLockLimit)
	}

	e.wantNoErr("an accept after the lock of the same attempt", e.accept(last, totpFirst))
	e.wantFactor("the factor after the accept", totpFirst, 0, false)

	if f := e.factor(); !f.LockedUntil.IsZero() {
		e.fail("the lock stays after a good code: %s", f.LockedUntil)
	}
}

func checkReservationAfterOtherLock(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	first := e.mustBegin(totpNow())
	at := totpNow()

	for i := 2; i <= stepup.TOTPLockLimit; i++ {
		e.mustBegin(at)
	}

	if f := e.factor(); f.LockedUntil.IsZero() {
		e.fail("the factor is not locked after %d attempts", stepup.TOTPLockLimit)
	}

	e.wantNoErr("an accept of the first reservation after the lock", e.accept(first, totpFirst))
	e.wantFactor("the factor after the accept", totpFirst, 0, false)
}

// checkDisabledStaleReservation: a reservation of an earlier count must not
// enable the factor again after the attempt at the upper limit disabled it.
func checkDisabledStaleReservation(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	first := e.mustBegin(totpNow())
	_, _ = e.driveFrom(1, totpNow(), stepup.TOTPDisableLimit)

	e.wantFactor("the factor at the upper limit", 0, stepup.TOTPDisableLimit, true)
	e.want("an accept of the stale reservation", e.accept(first, totpFirst), stepup.ErrDisabled)
	e.wantFactor("the factor after the stale accept", 0, stepup.TOTPDisableLimit, true)

	// ErrDisabled appends one refusal entry.
	e.wantCount(actionStepRefusal, 1)
}

func checkReservationsEnd(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	a := e.mustBegin(totpNow())

	e.wantNoErr("a reset", e.s.ResetTOTP(e.ctx(), totpPerson, e.entry(totpNow(), actionReset, totpFactor)))

	// A new factor with the ID of the earlier one does not revive the
	// reservation of the earlier one.
	e.active(totpPerson, totpFactor)
	e.want("an accept of a reservation of a reset factor", e.accept(a, totpFirst), stepup.ErrNotFound)
	e.wantFactor("the new factor", 0, 0, false)

	b := e.mustBegin(totpNow())

	e.enroll(totpPerson, totpNext)
	e.confirm(totpPerson, totpNext)

	// The earlier factor is gone. A new factor with its ID does not revive
	// its reservation.
	e.activeBack(totpFactor)
	e.want("an accept of a reservation of a replaced factor", e.accept(b, totpFirst), stepup.ErrNotFound)
}

// activeBack makes the factor id active again after a replace, with a reset
// first, so that the next accept meets a factor with the ID of the reservation.
func (e *totpEnv) activeBack(id string) {
	e.wantNoErr("a reset", e.s.ResetTOTP(e.ctx(), totpPerson, e.entry(totpNow(), actionReset, id)))
	e.active(totpPerson, id)
}

func checkEarlierStep(e *totpEnv) {
	e.active(totpPerson, totpFactor)
	e.wantNoErr("a sign-in step", e.signIn(totpFactor, totpSecond))

	e.want("an accept of an earlier step", e.accept(e.mustBegin(totpNow()), totpFirst), stepup.ErrUsed)
	e.wantFactor("the factor after the earlier step", totpSecond, 1, false)
}

func checkAcceptRace(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	a, b := e.mustBegin(totpNow()), e.mustBegin(totpNow())
	attempts := []stepup.Attempt{a, b}

	errs := runAll(len(attempts), func(i int) error { return e.accept(attempts[i], totpFirst) })

	if o := tallyTOTP(errs, stepup.ErrUsed); o.passed != 1 || o.refused != 1 {
		e.fail("two accepts of one step: %+v (%v), want 1 passed and 1 refused", o, errs)
	}
}

// runAll runs f n times at the same time and returns the errors in the order
// of the calls. f must not end the case.
func runAll(n int, f func(i int) error) []error {
	errs := make([]error, n)
	start := make(chan struct{})

	var wg sync.WaitGroup

	for i := range n {
		wg.Go(func() {
			<-start

			errs[i] = f(i)
		})
	}

	close(start)
	wg.Wait()

	return errs
}

// tallied is the count of the calls of a race that returned nil, and the
// count of those that returned the error that the race expects. A call that
// returned another error is in neither count.
type tallied struct {
	passed  int
	refused int
}

// tallyTOTP counts the results of a race.
func tallyTOTP(errs []error, want error) tallied {
	var o tallied

	for _, err := range errs {
		switch {
		case err == nil:
			o.passed++
		case errors.Is(err, want):
			o.refused++
		default:
		}
	}

	return o
}

func checkAttemptCounts(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	for i := 1; i <= totpFew; i++ {
		e.mustBegin(totpNow())
		e.wantFactor(fmt.Sprintf("the factor after attempt %d", i), 0, i, false)
	}

	e.wantCount(actionAttempt, totpFew)
	e.wantCount(actionLockout, 0)
}

func checkAttemptOtherScopeLockout(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()
	other := e.entry(at, actionLockout, totpFactor)
	other.Namespace = totpOtherScope

	_, err := e.s.BeginTOTPAttempt(e.ctx(), totpPerson, at, e.entry(at, actionAttempt, totpFactor), other)
	e.want("an attempt with a lockout entry of another scope", err, audit.ErrInvalidEntry)
	e.wantFactor("the factor after the refused attempt", 0, 0, false)
	e.wantCount(actionAttempt, 0)
	e.wantCount(actionLockout, 0)

	// The reservation of the refused attempt must not exist: the next attempt
	// counts 1.
	if a := e.mustBegin(at); a.Count != 1 {
		e.fail("the attempt after the refusal has the count %d, want 1", a.Count)
	}
}

func checkLocks(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()

	for range stepup.TOTPLockLimit {
		e.mustBegin(at)
	}

	f := e.wantFactor("the factor at the lock limit", 0, stepup.TOTPLockLimit, false)

	if !f.LockedUntil.Equal(at.Add(stepup.TOTPLockDuration)) {
		e.fail("the lock ends at %s, want %s", f.LockedUntil, at.Add(stepup.TOTPLockDuration))
	}

	e.wantCount(actionLockout, 1)

	_, err := e.begin(f.LockedUntil.Add(-time.Second))
	e.want("an attempt before the lock ends", err, stepup.ErrLocked)

	a, err := e.begin(f.LockedUntil)
	e.wantNoErr("an attempt when the lock ends", err)

	if a.Count != stepup.TOTPLockLimit+1 {
		e.fail("the attempt after the lock has the count %d, want %d", a.Count, stepup.TOTPLockLimit+1)
	}
}

func checkAttemptAtLockLimit(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	last, _ := e.driveTo(stepup.TOTPLockLimit)

	if last.Count != stepup.TOTPLockLimit {
		e.fail("the attempt at the lock limit has the count %d", last.Count)
	}

	e.wantCount(actionLockout, 1)
}

func checkAttemptAfterLock(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	_, at := e.driveTo(stepup.TOTPLockLimit)
	at = at.Add(-stepup.TOTPLockDuration)

	_, err := e.begin(at)
	e.want("an attempt after the lock limit", err, stepup.ErrLocked)

	// The refused attempt counts no failure, but its entry is the record of
	// the denial.
	e.wantFactor("the factor after the refused attempt", 0, stepup.TOTPLockLimit, false)
	e.wantCount(actionAttempt, stepup.TOTPLockLimit+1)
}

func checkDisables(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	_, at := e.driveTo(stepup.TOTPDisableLimit - 1)
	e.wantFactor("the factor before the upper limit", 0, stepup.TOTPDisableLimit-1, false)

	_, _ = e.driveFrom(stepup.TOTPDisableLimit-1, at, stepup.TOTPDisableLimit)
	e.wantFactor("the factor at the upper limit", 0, stepup.TOTPDisableLimit, true)
}

func checkAttemptAtUpperLimit(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	last, _ := e.driveTo(stepup.TOTPDisableLimit)

	if last.Count != stepup.TOTPDisableLimit {
		e.fail("the attempt at the upper limit has the count %d", last.Count)
	}

	e.wantNoErr("an accept at the upper limit", e.accept(last, totpFirst))
	e.wantFactor("the factor after the good code", totpFirst, 0, false)
}

func checkAttemptAfterDisable(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	_, at := e.driveTo(stepup.TOTPDisableLimit)

	_, err := e.begin(at.Add(totpLongAfter))
	e.want("an attempt after the upper limit", err, stepup.ErrDisabled)

	// The refused attempt counts no failure, but its entry is the record of
	// the denial.
	e.wantFactor("the factor after the refused attempt", 0, stepup.TOTPDisableLimit, true)
	e.wantCount(actionAttempt, stepup.TOTPDisableLimit+1)
}

func checkAttemptRace(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()
	errs := runAll(totpRacers, func(int) error {
		_, err := e.begin(at)

		return err
	})

	if o := tallyTOTP(errs, stepup.ErrLocked); o.passed != stepup.TOTPLockLimit || o.passed+o.refused != totpRacers {
		e.fail("%d attempts at once: %+v, want %d passed and the others ErrLocked", totpRacers, o,
			stepup.TOTPLockLimit)
	}

	e.wantFactor("the factor after the lock race", 0, stepup.TOTPLockLimit, false)

	// Up to the upper limit: 90 attempts in a row, then many at once.
	e.driveBack()
}

// driveBack resets the factor, sends the wrong codes up to the upper limit
// less 10, and then sends many at once: exactly 10 pass.
func (e *totpEnv) driveBack() {
	e.activeBack(totpFactor)

	_, at := e.driveTo(stepup.TOTPDisableLimit - stepup.TOTPLockLimit)

	errs := runAll(totpRacers, func(int) error {
		_, err := e.begin(at)

		return err
	})

	passed := 0

	for _, err := range errs {
		if err == nil {
			passed++
		}
	}

	if passed != stepup.TOTPLockLimit {
		e.fail("%d attempts at once before the upper limit: %d passed, want %d", totpRacers, passed,
			stepup.TOTPLockLimit)
	}

	e.wantFactor("the factor after the disable race", 0, stepup.TOTPDisableLimit, true)
}

func checkGoodCodeResets(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	e.mustBegin(totpNow())
	e.mustBegin(totpNow())

	a := e.mustBegin(totpNow())

	e.wantFactor("the factor after three attempts", 0, totpFew, false)
	e.wantNoErr("a good code", e.accept(a, totpFirst))
	e.wantFactor("the factor after the good code", totpFirst, 0, false)
}

func checkAcceptAfterReplace(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	a := e.mustBegin(totpNow())

	e.enroll(totpPerson, totpNext)
	e.confirm(totpPerson, totpNext)
	e.want("an accept for a replaced factor", e.accept(a, totpFirst), stepup.ErrNotFound)

	b := e.mustBeginFor(totpNext)

	e.wantNoErr("a reset", e.s.ResetTOTP(e.ctx(), totpPerson, e.entry(totpNow(), actionReset, totpNext)))
	e.want("an accept for a reset factor", e.accept(b, totpFirst), stepup.ErrNotFound)
	e.wantCount(actionStepRefusal, 1+1)
}

// mustBeginFor sends one attempt of the main person that must pass, for the
// active factor id.
func (e *totpEnv) mustBeginFor(id string) stepup.Attempt {
	at := totpNow()

	attempt, lockout := e.entry(at, actionAttempt, id), e.entry(at, actionLockout, id)

	a, err := e.s.BeginTOTPAttempt(e.ctx(), totpPerson, at, attempt, lockout)
	if err != nil {
		e.fail("begin an attempt for %s: %v", id, err)
	}

	return a
}

func checkReset(e *totpEnv) {
	e.active(totpOther, totpThird)
	e.active(totpPerson, totpFactor)
	e.enroll(totpPerson, totpNext)

	// A reset with a person ID that is not valid fails with ErrInvalid,
	// commits its denial entry and changes no factor.
	err := e.s.ResetTOTP(e.ctx(), "", e.entry(totpNow(), actionReset, totpFactor))
	e.want("a reset of an empty person ID", err, stepup.ErrInvalid)
	e.wantCount(actionReset, 1)
	e.factor()

	e.wantNoErr("a reset", e.s.ResetTOTP(e.ctx(), totpPerson, e.entry(totpNow(), actionReset, totpFactor)))

	_, err = e.s.TOTP(e.ctx(), totpPerson)
	e.want("the active factor after the reset", err, stepup.ErrNotFound)
	e.confirmErr(totpNext, stepup.ErrNotFound)
	e.wantCount(actionReset, 1+1)

	// The factor of another person stays.
	f, err := e.s.TOTP(e.ctx(), totpOther)
	e.wantNoErr("the factor of another person", err)

	if f.ID != totpThird {
		e.fail("the factor of another person is %s, want %s", f.ID, totpThird)
	}
}

// checkLastStep fails the case unless the last step is want.
func (e *totpEnv) checkLastStep(want int64) {
	if f := e.factor(); f.LastStep != want {
		e.fail("the last step is %d, want %d", f.LastStep, want)
	}
}

func checkSignInHigher(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	e.wantNoErr("step 5", e.signIn(totpFactor, totpFirst))
	e.checkLastStep(totpFirst)
	e.wantNoErr("step 6", e.signIn(totpFactor, totpSecond))
	e.checkLastStep(totpSecond)
}

func checkSignInEqual(e *totpEnv) {
	e.active(totpPerson, totpFactor)
	e.wantNoErr("step 5", e.signIn(totpFactor, totpFirst))

	e.wantCount(actionSignInRefusal, 0)

	for i, step := range []int64{totpFirst, totpEarlier} {
		e.want(fmt.Sprintf("step %d", step), e.signIn(totpFactor, step), stepup.ErrUsed)
		e.wantCount(actionSignInRefusal, i+1)
	}

	e.checkLastStep(totpFirst)
}

func checkSignInInactive(e *totpEnv) {
	e.enroll(totpPerson, totpFactor)
	e.want("a pending factor", e.signIn(totpFactor, totpFirst), stepup.ErrNotFound)
	e.wantCount(actionSignInRefusal, 1)

	e.confirm(totpPerson, totpFactor)

	e.want("an ID that is not the active factor", e.signIn(totpNext, totpSecond), stepup.ErrNotFound)
	e.wantCount(actionSignInRefusal, totpPair)

	at := totpNow()
	other := stepup.SignInStep{At: at, PersonID: totpOther, TOTPID: totpFactor, Step: totpSecond}
	err := e.s.AcceptSignInStep(e.ctx(), other, e.entry(at, actionSignInRefusal, totpFactor))
	e.want("a person with no factor", err, stepup.ErrNotFound)
	e.wantCount(actionSignInRefusal, totpFew)

	e.checkLastStep(0)
}

// checkEnrollNoPerson enrolls a factor for a person that no store holds. The
// refusal commits one entry and stores no factor.
func checkEnrollNoPerson(e *totpEnv) {
	at := totpNow()
	f := factorOf(totpMissing, totpFactor, at.Add(time.Hour))

	err := e.s.EnrollTOTP(e.ctx(), f, e.entry(at, actionEnroll, totpFactor))
	e.want("an enroll for a person that does not exist", err, stepup.ErrInvalid)
	e.wantCount(actionEnroll, 1)

	// The ID of the refused factor is free: an enroll of the same ID for a
	// person that exists passes.
	e.enroll(totpPerson, totpFactor)
	e.wantCount(actionEnroll, totpPair)
}

// testEnrollNotPerson enrolls a factor for a principal of the kind agent, for
// one of the kind service and for an ID that no principal has. Each call fails
// with ErrInvalid wrapped with principal.ErrNotFound and stores no factor.
func testEnrollNotPerson(e *totpEnv) {
	at := totpNow()
	agent, service := "agt-totp-1", "svc-totp-1"

	for i, p := range []struct {
		id   string
		kind principal.Kind
	}{{agent, principal.KindAgent}, {service, principal.KindService}} {
		rec := principal.Principal{
			CreatedAt:   at,
			UpdatedAt:   at,
			DisabledAt:  time.Time{},
			ID:          p.id,
			Subject:     fmt.Sprintf("not-person-totp-%d", i+1),
			DisplayName: "Name of " + p.id,
			Kind:        p.kind,
			Source:      principal.SourceLocal,
			Namespace:   "",
			GroupCount:  0,
			BreakGlass:  false,
		}

		created := totpEntry(at, "principal:create", principal.Ref(p.id))

		if err := e.s.CreatePrincipal(e.ctx(), rec, created); err != nil {
			e.fail("create the principal %s: %v", p.id, err)
		}
	}

	for i, id := range []string{agent, service, totpMissing} {
		f := factorOf(id, totpFactor, at.Add(time.Hour))

		err := e.s.EnrollTOTP(e.ctx(), f, e.entry(at, actionEnroll, totpFactor))
		e.want("an enroll for "+id, err, stepup.ErrInvalid)
		e.want("an enroll for "+id, err, principal.ErrNotFound)
		e.wantCount(actionEnroll, i+1)

		_, err = e.s.TOTP(e.ctx(), id)
		e.want("the factor of "+id, err, stepup.ErrNotFound)
	}

	// The ID of each refused factor is free: an enroll for a person passes.
	e.enroll(totpPerson, totpFactor)
}

// checkBeginBadID sends a person ID that is not an identifier. The refusal
// commits one entry and counts nothing.
func checkBeginBadID(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()

	for i, id := range []string{totpBadPerson, ""} {
		_, err := e.s.BeginTOTPAttempt(e.ctx(), id, at, e.entry(at, actionAttempt, totpFactor),
			e.entry(at, actionLockout, totpFactor))
		e.want("an attempt with the person ID "+fmt.Sprintf("%q", id), err, stepup.ErrInvalid)
		e.wantCount(actionAttempt, i+1)
	}

	e.wantFactor("after the refused attempts", 0, 0, false)
	e.wantCount(actionLockout, 0)
}

// checkAcceptOtherScope sends a refusal entry of another scope. The call fails
// with ErrInvalidEntry, the reservation stays and no entry is written.
func checkAcceptOtherScope(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	a := e.mustBegin(totpNow())
	other := e.entry(a.At, actionStepRefusal, a.TOTPID)
	other.Namespace = totpOtherScope

	err := e.s.AcceptStep(e.ctx(), a, totpFirst, a.At, other)
	e.want("an accept with a refusal entry of another scope", err, audit.ErrInvalidEntry)
	e.wantCount(actionStepRefusal, 0)
	e.wantFactor("the factor after the refused accept", 0, 1, false)

	// The reservation is not consumed: the same attempt still passes.
	e.wantNoErr("an accept of the same reservation", e.accept(a, totpFirst))
	e.wantFactor("the factor after the accept", totpFirst, 0, false)
	e.wantCount(actionStepRefusal, 0)
}

// checkAcceptCopy sends a copy of a live reservation with one changed field at
// a time: the count, the time, the expiry and the factor ID. Each call fails
// with ErrNotFound and the last step stays as it was. The real reservation
// still passes at the end, so no copy consumed it.
func checkAcceptCopy(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	a := e.mustBegin(totpNow())

	copies := []struct {
		what   string
		change func(a *stepup.Attempt)
	}{
		{"a changed count", func(a *stepup.Attempt) { a.Count++ }},
		{"a changed time", func(a *stepup.Attempt) { a.At = a.At.Add(time.Second) }},
		{"a changed expiry", func(a *stepup.Attempt) { a.ExpiresAt = a.ExpiresAt.Add(time.Hour) }},
		{"a changed factor ID", func(a *stepup.Attempt) { a.TOTPID = totpNext }},
	}

	for i, c := range copies {
		f := a
		c.change(&f)

		e.want("an accept of a copy with "+c.what, e.accept(f, totpFirst), stepup.ErrNotFound)
		e.checkLastStep(0)
		e.wantCount(actionStepRefusal, i+1)
	}

	e.wantNoErr("an accept of the real reservation", e.accept(a, totpFirst))
	e.checkLastStep(totpFirst)
}

// checkResetBadID sends a person ID that is not an identifier. The refusal
// commits one entry and changes no factor.
func checkResetBadID(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	err := e.s.ResetTOTP(e.ctx(), totpBadPerson, e.entry(totpNow(), actionReset, totpFactor))
	e.want("a reset with a person ID that is not valid", err, stepup.ErrInvalid)
	e.wantCount(actionReset, 1)
	e.factor()
}

// checkSignInBadID sends a person ID or a factor ID that is not valid. Each
// refusal commits one entry and changes nothing.
func checkSignInBadID(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()
	steps := []stepup.SignInStep{
		{At: at, PersonID: totpBadPerson, TOTPID: totpFactor, Step: totpFirst},
		{At: at, PersonID: totpPerson, TOTPID: totpBadFactor, Step: totpFirst},
		{At: at, PersonID: totpPerson, TOTPID: "", Step: totpFirst},
	}

	for i, st := range steps {
		err := e.s.AcceptSignInStep(e.ctx(), st, e.entry(at, actionSignInRefusal, totpFactor))
		e.want(fmt.Sprintf("a sign-in step with %q and %q", st.PersonID, st.TOTPID), err, stepup.ErrInvalid)
		e.wantCount(actionSignInRefusal, i+1)
	}

	e.checkLastStep(0)
}

// checkSignInFailBadID sends a person ID or a factor ID that is not valid.
// Each refusal commits one entry and counts nothing.
func checkSignInFailBadID(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()
	failures := []stepup.SignInFailure{
		{At: at, PersonID: totpBadPerson, TOTPID: totpFactor},
		{At: at, PersonID: totpPerson, TOTPID: totpBadFactor},
		{At: at, PersonID: totpPerson, TOTPID: ""},
	}

	for i, f := range failures {
		err := e.s.FailSignInStep(e.ctx(), f, e.entry(at, actionSignInLockout, totpFactor),
			e.entry(at, actionSignInRefusal, totpFactor))
		e.want(fmt.Sprintf("a failed check with %q and %q", f.PersonID, f.TOTPID), err, stepup.ErrInvalid)
		e.wantCount(actionSignInRefusal, i+1)
	}

	e.wantSignIn("after the refused checks", 0, time.Time{})
	e.wantCount(actionSignInLockout, 0)
}

func checkSignInFailInactive(e *totpEnv) {
	e.enroll(totpPerson, totpFactor)

	at := totpNow()
	e.want("a failed check on a pending factor", e.failSignIn(at), stepup.ErrNotFound)
	e.wantCount(actionSignInRefusal, 1)

	e.confirm(totpPerson, totpFactor)

	next := stepup.SignInFailure{At: at, PersonID: totpPerson, TOTPID: totpNext}
	err := e.s.FailSignInStep(e.ctx(), next, e.entry(at, actionSignInLockout, totpNext),
		e.entry(at, actionSignInRefusal, totpNext))
	e.want("a failed check on an ID that is not the active factor", err, stepup.ErrNotFound)
	e.wantCount(actionSignInRefusal, totpPair)

	other := stepup.SignInFailure{At: at, PersonID: totpOther, TOTPID: totpFactor}
	err = e.s.FailSignInStep(e.ctx(), other, e.entry(at, actionSignInLockout, totpFactor),
		e.entry(at, actionSignInRefusal, totpFactor))
	e.want("a failed check of a person with no factor", err, stepup.ErrNotFound)
	e.wantCount(actionSignInRefusal, totpFew)

	e.wantSignIn("after the refused checks", 0, time.Time{})
	e.wantCount(actionSignInLockout, 0)
}

func checkSignInCounters(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	e.stepKeepsCounters(totpFirst, nil)

	_, at := e.driveTo(stepup.TOTPLockLimit)

	e.stepKeepsCounters(totpFirst, stepup.ErrUsed)
	e.stepKeepsCounters(totpSecond, nil)

	_, _ = e.driveFrom(stepup.TOTPLockLimit, at, stepup.TOTPDisableLimit)

	e.stepKeepsCounters(totpSecond, stepup.ErrDisabled)
	e.stepKeepsCounters(totpThirdStep, stepup.ErrDisabled)

	// Each refusal has its own entry: the used step and the two steps of the
	// disabled factor.
	e.wantCount(actionSignInRefusal, totpFew)
}

func checkSignInDisabled(e *totpEnv) {
	e.active(totpPerson, totpFactor)
	e.wantNoErr("step 5", e.signIn(totpFactor, totpFirst))

	_, _ = e.driveTo(stepup.TOTPDisableLimit)

	e.checkLastStep(totpFirst)
	e.wantCount(actionSignInRefusal, 0)
	e.want("a higher step on a disabled factor", e.signIn(totpFactor, totpSecond), stepup.ErrDisabled)
	e.wantCount(actionSignInRefusal, 1)
	e.want("an equal step on a disabled factor", e.signIn(totpFactor, totpFirst), stepup.ErrDisabled)
	e.wantCount(actionSignInRefusal, totpPair)
	e.checkLastStep(totpFirst)
}

// stepKeepsCounters sends one sign-in step. It checks that the step returns
// want, and that the failure count, the lock and the disable stay.
func (e *totpEnv) stepKeepsCounters(step int64, want error) {
	before := e.factor()

	e.want(fmt.Sprintf("step %d", step), e.signIn(totpFactor, step), want)

	after := e.factor()
	if after.Failures != before.Failures || !after.LockedUntil.Equal(before.LockedUntil) ||
		after.Disabled != before.Disabled {
		e.fail("step %d changed the counters from %d, %s, %t to %d, %s, %t", step, before.Failures,
			before.LockedUntil, before.Disabled, after.Failures, after.LockedUntil, after.Disabled)
	}
}

func checkSignInRace(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	errs := runAll(totpPair, func(int) error { return e.signIn(totpFactor, totpThirdStep) })

	if o := tallyTOTP(errs, stepup.ErrUsed); o.passed != 1 || o.refused != 1 {
		e.fail("two sign-in steps: %+v (%v), want 1 passed and 1 refused", o, errs)
	}
}

func checkSignInLocks(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()

	for i := 1; i < stepup.TOTPSignInMaxFailures; i++ {
		e.wantNoErr("a failed sign-in check", e.failSignIn(at))
	}

	e.wantSignIn("before the fifth check", stepup.TOTPSignInMaxFailures-1, time.Time{})
	e.wantCount(actionSignInLockout, 0)

	e.wantNoErr("the fifth failed sign-in check", e.failSignIn(at))
	e.wantSignIn("after the fifth check", stepup.TOTPSignInMaxFailures, at.Add(stepup.TOTPLockDuration))
	e.wantCount(actionSignInLockout, 1)
}

func checkSignInLocked(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()
	e.lockSignIn(at)

	e.want("a good step while locked", e.signInAt(totpFactor, totpFirst, at), stepup.ErrLocked)
	e.checkLastStep(0)
	e.wantCount(actionSignInRefusal, 1)

	e.want("a second good step while locked", e.signInAt(totpFactor, totpSecond, at), stepup.ErrLocked)
	e.wantCount(actionSignInRefusal, totpPair)
	e.wantSignIn("after the refusals", stepup.TOTPSignInMaxFailures, at.Add(stepup.TOTPLockDuration))
}

func checkSignInFailWhileLocked(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()
	e.lockSignIn(at)

	e.wantCount(actionSignInRefusal, 0)

	e.want("a failed check while locked", e.failSignIn(at.Add(time.Minute)), stepup.ErrLocked)
	e.wantSignIn("after the failed check", stepup.TOTPSignInMaxFailures, at.Add(stepup.TOTPLockDuration))
	e.wantCount(actionSignInLockout, 1)
	e.wantCount(actionSignInRefusal, 1)
}

func checkSignInLockEnds(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()
	e.lockSignIn(at)

	end := at.Add(stepup.TOTPLockDuration)

	e.want("a step before the end of the lock", e.signInAt(totpFactor, totpFirst, end.Add(-time.Second)),
		stepup.ErrLocked)
	// The first failed check after the lock starts the count again at 1.
	e.wantNoErr("a failed check at the end of the lock", e.failSignIn(end))
	e.wantSignIn("after the check at the end of the lock", 1, end)
	e.wantCount(actionSignInLockout, 1)

	e.wantNoErr("a step at the end of the lock", e.signInAt(totpFactor, totpFirst, end))
	e.checkLastStep(totpFirst)
}

func checkSignInReset(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()

	for range stepup.TOTPSignInMaxFailures - 1 {
		e.wantNoErr("a failed sign-in check", e.failSignIn(at))
	}

	e.wantNoErr("a good step", e.signInAt(totpFactor, totpFirst, at))
	e.wantSignIn("after the good step", 0, time.Time{})

	// With the count at 0, the next four failures do not lock.
	for range stepup.TOTPSignInMaxFailures - 1 {
		e.wantNoErr("a failed check after the good step", e.failSignIn(at))
	}

	e.wantSignIn("after four more checks", stepup.TOTPSignInMaxFailures-1, time.Time{})
}

func checkSignInApart(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()
	e.lockSignIn(at)

	if f := e.factor(); f.Failures != 0 || !f.LockedUntil.IsZero() || f.Disabled {
		e.fail("a sign-in lock changed the step-up: failures %d, lock %s, disabled %t", f.Failures, f.LockedUntil,
			f.Disabled)
	}

	// The step-up still passes, and a step-up lock leaves the sign-in state.
	_, stepUpEnd := e.driveTo(stepup.TOTPLockLimit)

	if f := e.factor(); f.LockedUntil.IsZero() || f.Failures != stepup.TOTPLockLimit {
		e.fail("the step-up is not locked after %d attempts: %+v", stepup.TOTPLockLimit, f)
	}

	e.wantSignIn("after the step-up lock", stepup.TOTPSignInMaxFailures, at.Add(stepup.TOTPLockDuration))

	// The step-up lock is over at stepUpEnd. A good sign-in after both locks
	// sets the sign-in count to 0 and leaves the step-up counters.
	e.wantNoErr("a sign-in step after both locks", e.signInAt(totpFactor, totpFirst, stepUpEnd))
	e.wantSignIn("after the good step", 0, at.Add(stepup.TOTPLockDuration))

	if f := e.factor(); f.Failures != stepup.TOTPLockLimit {
		e.fail("the sign-in step changed the step-up failures to %d", f.Failures)
	}
}

func checkSignInEntries(e *totpEnv) {
	e.active(totpPerson, totpFactor)

	at := totpNow()
	other := e.entry(at, actionSignInLockout, totpFactor)
	other.Namespace = totpOtherScope

	refusal := e.entry(at, actionSignInRefusal, totpFactor)

	lockout := e.entry(at, actionSignInLockout, totpFactor)

	err := e.s.FailSignInStep(e.ctx(), signInFailure(at), other, refusal)
	e.want("a failed check with a lockout entry of another scope", err, audit.ErrInvalidEntry)
	e.wantSignIn("after the refused check", 0, time.Time{})

	err = e.s.FailSignInStep(e.ctx(), signInFailure(at), lockout, other)
	e.want("a failed check with a refusal entry of another scope", err, audit.ErrInvalidEntry)
	e.wantSignIn("after the refused check", 0, time.Time{})

	// A good step needs no refusal entry, so only the check of the entry
	// before any write refuses this call.
	st := stepup.SignInStep{At: at, PersonID: totpPerson, TOTPID: totpFactor, Step: totpFirst}
	err = e.s.AcceptSignInStep(e.ctx(), st, other)
	e.want("a good step with a refusal entry of another scope", err, audit.ErrInvalidEntry)
	e.checkLastStep(0)

	e.lockSignIn(at)

	err = e.s.FailSignInStep(e.ctx(), signInFailure(at), lockout, other)
	e.want("a locked check with a refusal entry of another scope", err, audit.ErrInvalidEntry)

	err = e.s.AcceptSignInStep(e.ctx(), st, other)
	e.want("a locked step with a refusal entry of another scope", err, audit.ErrInvalidEntry)
	e.wantCount(actionSignInRefusal, 0)
	e.checkLastStep(0)
}
