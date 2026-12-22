package stepuptest

import (
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// The values that the cases use.
const (
	day          = 24 * time.Hour
	fewAttempts  = 3
	twice        = 2
	someAttempts = 5
	copyCount    = 7
	personOne    = "prn-p1"
	personTwo    = "prn-p2"
	factorOne    = "tot-1"
	factorTwo    = "tot-2"
	factorNine   = "tot-9"
	factorOther  = "tot-other"
	slashBad     = "prn/bad"
	// confirmStep is the time step of the code of a confirm.
	confirmStep = 1
	// firstStep is the time step that a case accepts first.
	firstStep = 1000
	// startSecond is the second of the first attempt of a case.
	startSecond = 100
	// confirmSecond is the second of the confirm of a factor.
	confirmSecond = 10
	// smallBatch is a count of attempts below the lock limit.
	smallBatch = stepup.TOTPLockLimit - 1
	// racers is the count of calls at the same time.
	racers = 8
	// badPerson and badFactor are IDs that no store accepts.
	badPerson = "prn bad"
	badFactor = "tot bad"
	// otherScope is a scope that a refusal entry must not name.
	otherScope = namespace.Name("acme")
	// sealedTooLong is one byte above the largest sealed value that a store
	// takes.
	sealedTooLong = 4097
)

// totpFixture is one person with one active factor, and the means to make
// attempts on it. Each call makes new object names, so that a case can count
// the entries of one call.
type totpFixture struct {
	t      *testing.T
	s      TOTPStore
	person string
	factor string
	n      atomic.Int64
}

// newFixture creates a person with the ID person, enrolls the factor with
// the ID factor and confirms it.
func newFixture(t *testing.T, s TOTPStore, person, factor string) *totpFixture {
	t.Helper()
	f := new(totpFixture)
	f.t = t
	f.s = s
	f.person = person
	f.factor = factor
	mustTOTPPrincipal(t, s, totpPrincipalOf(person, "user-"+person, principal.KindPerson))
	f.enroll(factor, []byte{1, 2, 3})
	f.confirm(factor)
	return f
}

// newPending returns the pending factor id of the person.
func newPending(person, id string, sealed []byte) stepup.TOTP {
	var f stepup.TOTP
	f.ID = id
	f.PersonID = person
	f.Sealed = sealed
	f.Pending = true
	f.PendingUntil = totpAt(pendingUntilSecond)
	return f
}

// object returns a new object name of the kind kind.
func (f *totpFixture) object(kind string) string {
	return "totp:" + kind + "-" + f.person + "-" + strconv.FormatInt(f.n.Add(1), 10)
}

// entry returns a valid denial entry for a new object of the kind kind.
func (f *totpFixture) entry(kind string) audit.Entry {
	return serverEntry(f.object(kind), totpAt(entrySecond))
}

// successEntry returns a valid success entry for a new object of the kind
// kind.
func (f *totpFixture) successEntry(kind string) audit.Entry {
	return serverSuccessEntry(f.object(kind), totpAt(entrySecond))
}

func (f *totpFixture) enroll(id string, sealed []byte) {
	f.t.Helper()
	err := f.s.EnrollTOTP(
		f.t.Context(),
		newPending(f.person, id, sealed),
		f.successEntry("enroll"),
		f.entry("enroll-refusal"),
	)
	if err != nil {
		f.t.Fatalf("enroll %s: %v", id, err)
	}
}

func (f *totpFixture) confirm(id string) {
	f.t.Helper()
	_, err := f.s.ConfirmTOTP(
		f.t.Context(),
		stepup.TOTPConfirm{TOTPRef: stepup.TOTPRef{PersonID: f.person, ID: id}, Step: confirmStep, At: totpAt(confirmSecond), Generation: 0},
		f.successEntry("confirm"),
		f.entry("confirm-refusal"),
	)
	if err != nil {
		f.t.Fatalf("confirm %s: %v", id, err)
	}
	f.factor = id
}

// factorNow returns the active factor.
func (f *totpFixture) factorNow() stepup.TOTP {
	f.t.Helper()
	got, err := f.s.TOTP(f.t.Context(), f.person)
	if err != nil {
		f.t.Fatalf("read the factor of %s: %v", f.person, err)
	}
	return got
}

// begun is the result of one attempt: the reservation, the object of the
// attempt entry and the object of the lockout entry.
type begun struct {
	attempt stepup.Attempt
	entry   string
	lockout string
	err     error
}

// begin makes one attempt at the time at, with new entries.
func (f *totpFixture) begin(at time.Time) begun {
	e := f.entry("attempt")
	l := f.entry("lockout")
	var b begun
	b.entry = e.Object
	b.lockout = l.Object
	b.attempt, b.err = f.s.BeginTOTPAttempt(f.t.Context(), f.person, at, e, l)
	return b
}

func (f *totpFixture) mustBegin(at time.Time) stepup.Attempt {
	f.t.Helper()
	b := f.begin(at)
	if b.err != nil {
		f.t.Fatalf("begin an attempt at %s: %v", at.Format(time.RFC3339), b.err)
	}
	return b.attempt
}

// drive makes n attempts. After an attempt that locks the factor, the next
// attempt is at the end of the lock. It returns the reservations and the time
// of the next attempt.
func (f *totpFixture) drive(n int, at time.Time) ([]stepup.Attempt, time.Time) {
	f.t.Helper()
	out := make([]stepup.Attempt, 0, n)
	for range n {
		a := f.mustBegin(at)
		out = append(out, a)
		if a.Count%stepup.TOTPLockLimit == 0 {
			at = f.factorNow().LockedUntil
		}
	}
	return out, at
}

// accept accepts one step of the reservation a. It returns the object
// of the refusal entry and the error.
func (f *totpFixture) accept(a stepup.Attempt, step int64, at time.Time) (string, error) {
	f.t.Helper()
	e := f.entry("refusal")
	return e.Object, f.s.AcceptStep(f.t.Context(), a, step, at, e)
}

func (f *totpFixture) mustAccept(a stepup.Attempt, step int64) {
	f.t.Helper()
	if _, err := f.accept(a, step, a.At); err != nil {
		f.t.Fatalf("accept step %d: %v", step, err)
	}
}

// refuseAccept accepts a, expects the error want and one refusal entry.
func (f *totpFixture) refuseAccept(a stepup.Attempt, step int64, at time.Time, want error) {
	f.t.Helper()
	object, err := f.accept(a, step, at)
	wantErr(f.t, "accept", err, want)
	countAbout(f.t, f.s, object, 1)
}

// signIn calls AcceptSignInStep with a new refusal entry.
func (f *totpFixture) signIn(step int64, at time.Time) (string, error) {
	e := f.entry("signin")
	return e.Object, f.s.AcceptSignInStep(
		f.t.Context(), stepup.TOTPRef{PersonID: f.person, ID: f.factor}, step, at, e,
	)
}

func (f *totpFixture) mustSignIn(step int64, at time.Time) {
	f.t.Helper()
	if _, err := f.signIn(step, at); err != nil {
		f.t.Fatalf("sign-in step %d: %v", step, err)
	}
}

// refuseSignIn expects the error want and one refusal entry.
func (f *totpFixture) refuseSignIn(step int64, at time.Time, want error) {
	f.t.Helper()
	object, err := f.signIn(step, at)
	wantErr(f.t, "sign-in step", err, want)
	countAbout(f.t, f.s, object, 1)
}

// failed is the result of one FailSignInStep call: the objects of the
// refusal entry and of the lockout entry, and the error.
type failed struct {
	refusal string
	lockout string
	err     error
}

// fail calls FailSignInStep with new entries.
func (f *totpFixture) fail(at time.Time) failed {
	r := f.entry("signin-refusal")
	l := f.entry("signin-lockout")
	var out failed
	out.refusal = r.Object
	out.lockout = l.Object
	out.err = f.s.FailSignInStep(
		f.t.Context(), stepup.TOTPRef{PersonID: f.person, ID: f.factor}, at, r, l,
	)
	return out
}

// failN makes n failed checks that all pass, and returns their results.
func (f *totpFixture) failN(n int, at time.Time) []failed {
	f.t.Helper()
	out := make([]failed, 0, n)
	for range n {
		r := f.fail(at)
		if r.err != nil {
			f.t.Fatalf("failed sign-in check: %v", r.err)
		}
		out = append(out, r)
	}
	return out
}

// wantNoEntries expects that none of the objects has an entry.
func wantNoEntries(t *testing.T, s audit.Store, objects ...string) {
	t.Helper()
	for _, o := range objects {
		countAbout(t, s, o, 0)
	}
}

// foreign returns e with another scope.
func foreign(e audit.Entry) audit.Entry {
	e.Namespace = otherScope
	return e
}

func wantErr(t *testing.T, what string, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("%s: err = %v, want %v", what, got, want)
	}
}

// countAbout expects that the audit log holds want entries about object.
func countAbout(t *testing.T, s audit.Store, object string, want int) {
	t.Helper()
	got := 0
	var page audit.Page
	page.Size = auditPageSize
	for {
		listing, err := s.List(t.Context(), audit.ServerScope, page)
		if err != nil {
			t.Fatalf("list audit entries: %v", err)
		}
		for i := range listing.Entries {
			if listing.Entries[i].Object == object {
				got++
			}
		}
		if !listing.More || len(listing.Entries) == 0 {
			break
		}
		page.Before = listing.Entries[len(listing.Entries)-1].Sequence
	}
	if got != want {
		t.Fatalf("entries about %s = %d, want %d", object, got, want)
	}
}

// stateKind is the expected lock and disable state of a factor.
type stateKind int

// The lock and disable states of a factor.
const (
	// stateActive is a factor with no lock and no disable.
	stateActive stateKind = iota
	// stateLocked is a factor with a lock and no disable.
	stateLocked
	// stateDisabled is a factor with a lock and a disable.
	stateDisabled
)

// wantState expects the step-up state of the active factor.
func (f *totpFixture) wantState(failures int, lastStep int64, state stateKind) {
	f.t.Helper()
	locked := state != stateActive
	disabled := state == stateDisabled
	got := f.factorNow()
	if got.Failures != failures || got.LastStep != lastStep || got.Disabled != disabled ||
		got.LockedUntil.IsZero() == locked {
		f.t.Fatalf(
			"factor state = failures %d, step %d, locked until %s, disabled %t; want failures %d, step %d, locked %t, disabled %t",
			got.Failures,
			got.LastStep,
			got.LockedUntil,
			got.Disabled,
			failures,
			lastStep,
			locked,
			disabled,
		)
	}
}

// atOnce runs fn n times at the same time and returns the n errors.
func atOnce(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			errs[i] = fn(i)
		})
	}
	close(start)
	wg.Wait()
	return errs
}

// tallyResult holds the counts of tally.
type tallyResult struct {
	passed  int
	refused int
	other   int
}

// tally counts the errors that are nil, the errors that match want and the
// other errors.
func tally(errs []error, want error) tallyResult {
	var out tallyResult
	for _, err := range errs {
		switch {
		case err == nil:
			out.passed++
		case errors.Is(err, want):
			out.refused++
		default:
			out.other++
		}
	}
	return out
}
