package stepuptest_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/stepup/stepuptest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// fault names a rule that the fake store breaks.
type fault int

const (
	// signInCountsFailure counts a failure when a sign-in step is not higher.
	signInCountsFailure fault = iota + 1
	// signInIgnoresDisable accepts a sign-in step for a disabled factor.
	signInIgnoresDisable
	// signInRacy checks a sign-in step and stores it in two critical sections.
	signInRacy
	// signInNeverLocks sets no sign-in lock.
	signInNeverLocks
	// signInNeverRestarts keeps counting after a lock that has ended.
	signInNeverRestarts
	// signInAcceptsWhenLocked accepts a sign-in step while the sign-in lock holds.
	signInAcceptsWhenLocked
	// signInRefusesSilently appends no entry for a sign-in step that the lock refuses.
	signInRefusesSilently
	// signInCountsWhileLocked counts a failed check while the sign-in lock holds.
	signInCountsWhileLocked
	// signInFailRefusesSilently appends no entry for a failed check that the
	// sign-in lock refuses.
	signInFailRefusesSilently
	// signInUsedSilently appends no entry for a sign-in step that is not
	// higher than the last step.
	signInUsedSilently
	// signInNotFoundSilently appends no entry for a sign-in step of a factor
	// that is not active.
	signInNotFoundSilently
	// signInFailNotFoundSilently appends no entry for a failed check of a
	// factor that is not active.
	signInFailNotFoundSilently
	// signInKeepsCount keeps the sign-in count after a good step.
	signInKeepsCount
	// signInSharesStepUp counts a failed sign-in check on the step-up count too.
	signInSharesStepUp
	// acceptKeepsReservation does not consume a reservation.
	acceptKeepsReservation
	// acceptSkipsRecord does not compare a reservation with its record.
	acceptSkipsRecord
	// acceptIgnoresExpiry accepts a reservation after its expiry.
	acceptIgnoresExpiry
	// acceptIgnoresDisable accepts a stale reservation of a disabled factor.
	acceptIgnoresDisable
	// acceptKeepsFailures keeps the failure count after a good code.
	acceptKeepsFailures
	// acceptRacy consumes a reservation in a second critical section.
	acceptRacy
	// acceptRefusesSilently appends no entry for an accept that it refuses.
	acceptRefusesSilently
	// beginNeverLocks sets no lock.
	beginNeverLocks
	// beginNeverDisables sets no disable.
	beginNeverDisables
	// beginCountsWhenLocked counts an attempt that the lock refuses.
	beginCountsWhenLocked
	// beginRefusesSilently appends no entry for an attempt that the lock or
	// the disable refuses, or that has no active factor.
	beginRefusesSilently
	// beginRacy checks the lock and counts in two critical sections.
	beginRacy
	// confirmKeepsEarlier keeps the earlier factor at a confirm.
	confirmKeepsEarlier
	// confirmIgnoresExpiry confirms a pending factor after its wait.
	confirmIgnoresExpiry
	// enrollAcceptsAnything checks no field of a factor.
	enrollAcceptsAnything
	// enrollOverwritesID replaces a stored factor that has the ID of the new
	// factor.
	enrollOverwritesID
	// refusalWritesNoEntry appends no entry for an enroll, a confirm or a reset
	// that it refuses.
	refusalWritesNoEntry
	// resetKeepsPending keeps the pending factor at a reset.
	resetKeepsPending
	// resetKeepsReservations keeps the reservations of a factor that a reset
	// or a confirm deleted.
	resetKeepsReservations
	// enrollAcceptsUnknownPerson enrolls a factor for a person that does not
	// exist.
	enrollAcceptsUnknownPerson
	// enrollAcceptsNotPerson enrolls a factor for a principal that is not a
	// person.
	enrollAcceptsNotPerson
	// beginAcceptsBadID does not refuse a person ID that is not valid.
	beginAcceptsBadID
	// signInAcceptsBadID does not refuse a person ID or a factor ID that is not
	// valid at a sign-in step.
	signInAcceptsBadID
	// signInFailAcceptsBadID does not refuse a person ID or a factor ID that is
	// not valid at a failed sign-in check.
	signInFailAcceptsBadID
	// acceptTakesOtherScope accepts a step with a refusal entry of another
	// scope and consumes the reservation.
	acceptTakesOtherScope
	// resetAcceptsBadID does not refuse a person ID that is not valid at a
	// reset.
	resetAcceptsBadID
)

// maxFakeIDLength is the longest ID that the fake store accepts.
const maxFakeIDLength = 64

// validPersonID reports whether id is a person ID that a store accepts.
func validPersonID(id string) bool { return ident.Valid(id, maxFakeIDLength) }

// validFactorID reports whether id is a factor ID that a store accepts.
func validFactorID(id string) bool {
	return strings.HasPrefix(id, "tot-") && ident.Valid(id, maxFakeIDLength)
}

// attemptRow is the record of one reservation.
type attemptRow struct {
	a        stepup.Attempt
	consumed bool
}

// fakeStore is an in-memory TOTP store.
type fakeStore struct {
	stepuptest.TOTPStore

	factors  map[string]*stepup.TOTP
	persons  map[string]bool
	attempts map[string]*attemptRow
	faults   map[fault]bool
	log      []audit.Entry
	seq      int
	arrived  int
	met      chan struct{}
	mu       sync.Mutex
}

// newFakeStore returns a store that breaks the rules of faults, and no other.
func newFakeStore(faults ...fault) *fakeStore {
	broken := make(map[fault]bool, len(faults))
	for _, f := range faults {
		broken[f] = true
	}

	return &fakeStore{
		TOTPStore: nil,
		factors:   map[string]*stepup.TOTP{},
		persons:   map[string]bool{},
		attempts:  map[string]*attemptRow{},
		faults:    broken,
		log:       nil,
		seq:       0,
		arrived:   0,
		met:       make(chan struct{}),
		mu:        sync.Mutex{},
	}
}

func (s *fakeStore) CreatePrincipal(_ context.Context, p principal.Principal, _ audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Only a person holds a factor, unless the fault lifts the rule.
	s.persons[p.ID] = p.Kind == principal.KindPerson || s.faults[enrollAcceptsNotPerson]

	return nil
}

func (s *fakeStore) Append(_ context.Context, _ namespace.Fence, e audit.Entry) (audit.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.log = append(s.log, e)

	return e, nil
}

func (s *fakeStore) List(_ context.Context, _ namespace.Name, _ audit.Page) (audit.Listing, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := slices.Clone(s.log)
	slices.Reverse(out)

	return audit.Listing{Entries: out, More: false}, nil
}

func (s *fakeStore) EnrollTOTP(_ context.Context, f stepup.TOTP, e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.persons[f.PersonID] && !s.faults[enrollAcceptsUnknownPerson] {
		return s.refuse(e, fmt.Errorf("%w: %w", stepup.ErrInvalid, principal.ErrNotFound))
	}

	if s.enrollRefused(f) {
		return s.refuse(e, stepup.ErrInvalid)
	}

	for id, old := range s.factors {
		if old.PersonID == f.PersonID && old.Pending {
			delete(s.factors, id)
		}
	}

	f.Sealed = slices.Clone(f.Sealed)
	s.factors[f.ID] = &f
	s.log = append(s.log, e)

	return nil
}

func (s *fakeStore) ConfirmTOTP(_ context.Context, personID, id string, at time.Time, e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	f := s.factors[id]
	if f == nil || f.PersonID != personID || !f.Pending {
		return s.refuse(e, stepup.ErrNotFound)
	}

	if !s.faults[confirmIgnoresExpiry] && !at.Before(f.PendingUntil) {
		return s.refuse(e, stepup.ErrExpired)
	}

	if !s.faults[confirmKeepsEarlier] {
		s.deleteOthers(personID, id)
	}

	f.Pending = false
	f.PendingUntil = time.Time{}
	s.log = append(s.log, e)

	return nil
}

func (s *fakeStore) TOTP(_ context.Context, personID string) (stepup.TOTP, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	f, ok := s.active(personID)
	if !ok {
		return stepup.TOTP{}, stepup.ErrNotFound
	}

	return *f, nil
}

func (s *fakeStore) BeginTOTPAttempt(
	ctx context.Context, personID string, at time.Time, e, lockout audit.Entry,
) (stepup.Attempt, error) {
	if lockout.Namespace != audit.ServerScope {
		return stepup.Attempt{}, audit.ErrInvalidEntry
	}

	if !validPersonID(personID) && !s.faults[beginAcceptsBadID] {
		return stepup.Attempt{}, s.refuseInvalid(e)
	}

	if s.faults[beginRacy] {
		return s.beginApart(ctx, personID, at, e, lockout)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	f, ok := s.active(personID)
	if !ok {
		if !s.faults[beginRefusesSilently] {
			s.log = append(s.log, e)
		}

		return stepup.Attempt{}, stepup.ErrNotFound
	}

	if err := s.refusal(f, at); err != nil {
		if s.faults[beginCountsWhenLocked] {
			f.Failures++
		}

		if !s.faults[beginRefusesSilently] {
			s.log = append(s.log, e)
		}

		return stepup.Attempt{}, err
	}

	return s.count(f, at, e, lockout), nil
}

func (s *fakeStore) AcceptStep(
	ctx context.Context, a stepup.Attempt, step int64, at time.Time, refusal audit.Entry,
) error {
	if refusal.Namespace != audit.ServerScope && !s.faults[acceptTakesOtherScope] {
		return audit.ErrInvalidEntry
	}

	err := s.acceptReserved(ctx, a, step, at)

	refused := errors.Is(err, stepup.ErrNotFound) || errors.Is(err, stepup.ErrExpired) ||
		errors.Is(err, stepup.ErrUsed) || errors.Is(err, stepup.ErrDisabled)
	if refused && !s.faults[acceptRefusesSilently] {
		s.mu.Lock()
		s.log = append(s.log, refusal)
		s.mu.Unlock()
	}

	return err
}

func (s *fakeStore) AcceptSignInStep(ctx context.Context, st stepup.SignInStep, refusal audit.Entry) error {
	if refusal.Namespace != audit.ServerScope {
		return audit.ErrInvalidEntry
	}

	if s.badRef(signInAcceptsBadID, st.PersonID, st.TOTPID) {
		return s.refuseInvalid(refusal)
	}

	if s.faults[signInRacy] {
		done, err := s.acceptSignInStepRacy(ctx, st)
		if done {
			return err
		}
	}

	return s.acceptSignInLocked(st, refusal)
}

func (s *fakeStore) FailSignInStep(_ context.Context, sf stepup.SignInFailure, lockout, refusal audit.Entry) error {
	if lockout.Namespace != audit.ServerScope || refusal.Namespace != audit.ServerScope {
		return audit.ErrInvalidEntry
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.badRef(signInFailAcceptsBadID, sf.PersonID, sf.TOTPID) {
		return s.refuse(refusal, stepup.ErrInvalid)
	}

	f, ok := s.active(sf.PersonID)
	if !ok || f.ID != sf.TOTPID {
		if !s.faults[signInFailNotFoundSilently] {
			s.log = append(s.log, refusal)
		}

		return stepup.ErrNotFound
	}

	if sf.At.Before(f.SignInLockedUntil) && !s.faults[signInCountsWhileLocked] {
		if !s.faults[signInFailRefusesSilently] {
			s.log = append(s.log, refusal)
		}

		return stepup.ErrLocked
	}

	s.countSignInFailure(f, sf.At, lockout)

	return nil
}

func (s *fakeStore) ResetTOTP(_ context.Context, personID string, e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !validPersonID(personID) && !s.faults[resetAcceptsBadID] {
		return s.refuse(e, stepup.ErrInvalid)
	}

	for id, f := range s.factors {
		if f.PersonID != personID || (f.Pending && s.faults[resetKeepsPending]) {
			continue
		}

		s.deleteFactor(id)
	}

	s.log = append(s.log, e)

	return nil
}

// acceptReserved is AcceptStep before the refusal entry.
func (s *fakeStore) acceptReserved(ctx context.Context, a stepup.Attempt, step int64, at time.Time) error {
	if s.faults[acceptRacy] {
		return s.acceptApart(ctx, a, step, at)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	row, err := s.reservation(a, at)
	if err != nil {
		return err
	}

	if !s.faults[acceptKeepsReservation] {
		row.consumed = true
	}

	f, ok := s.factors[a.TOTPID]
	if !ok || f == nil {
		return stepup.ErrNotFound
	}

	return s.setStep(f, step)
}

// enrollRefused reports whether the enroll of f is a refusal. A refused enroll
// changes nothing, so the check comes before the delete. The caller holds the
// lock.
func (s *fakeStore) enrollRefused(f stepup.TOTP) bool {
	if !s.faults[enrollAcceptsAnything] &&
		(!f.Pending || !strings.HasPrefix(f.ID, "tot-") || f.PersonID == "" || len(f.Sealed) == 0) {
		return true
	}

	if !s.persons[f.PersonID] && !s.faults[enrollAcceptsUnknownPerson] {
		return true
	}

	_, used := s.factors[f.ID]

	return used && !s.faults[enrollOverwritesID]
}

// badRef reports whether a call with the IDs is a refusal: a person ID or a
// factor ID that is not valid, unless the fault breaks that rule.
func (s *fakeStore) badRef(skip fault, personID, factorID string) bool {
	return !s.faults[skip] && (!validPersonID(personID) || !validFactorID(factorID))
}

// acceptSignInLocked is AcceptSignInStep after the checks of the arguments.
func (s *fakeStore) acceptSignInLocked(st stepup.SignInStep, refusal audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	f, ok := s.active(st.PersonID)
	if !ok || f.ID != st.TOTPID {
		if !s.faults[signInNotFoundSilently] {
			s.log = append(s.log, refusal)
		}

		return stepup.ErrNotFound
	}

	if err := s.signInRefusal(f, st.At, refusal); err != nil {
		return err
	}

	if st.Step <= f.LastStep {
		if s.faults[signInCountsFailure] {
			f.Failures++
		}

		if !s.faults[signInUsedSilently] {
			s.log = append(s.log, refusal)
		}

		return stepup.ErrUsed
	}

	f.LastStep = st.Step

	if !s.faults[signInKeepsCount] {
		f.SignInFailures = 0
	}

	return nil
}

// refuseInvalid takes the lock, appends e and returns stepup.ErrInvalid.
func (s *fakeStore) refuseInvalid(e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.refuse(e, stepup.ErrInvalid)
}

// refuse appends e, the entry of the denial, and returns refusal. The caller
// holds the lock.
func (s *fakeStore) refuse(e audit.Entry, refusal error) error {
	if !s.faults[refusalWritesNoEntry] {
		s.log = append(s.log, e)
	}

	return refusal
}

// countSignInFailure counts one failed sign-in check of f at the time at, and
// sets the sign-in lock and appends lockout at the limit. The caller holds the
// lock.
func (s *fakeStore) countSignInFailure(f *stepup.TOTP, at time.Time, lockout audit.Entry) {
	// A count at the limit belongs to a lock that has ended: start again.
	if f.SignInFailures >= stepup.TOTPSignInMaxFailures && !s.faults[signInNeverRestarts] {
		f.SignInFailures = 0
	}

	f.SignInFailures++

	if s.faults[signInSharesStepUp] {
		f.Failures++
	}

	if f.SignInFailures == stepup.TOTPSignInMaxFailures && !s.faults[signInNeverLocks] {
		f.SignInLockedUntil = at.Add(stepup.TOTPLockDuration)
		s.log = append(s.log, lockout)
	}
}

// signInRefusal returns the error of a sign-in step that the disable or the
// sign-in lock of f refuses, and appends refusal for the lock. The caller holds
// the lock.
func (s *fakeStore) signInRefusal(f *stepup.TOTP, at time.Time, refusal audit.Entry) error {
	if f.Disabled && !s.faults[signInIgnoresDisable] {
		if !s.faults[signInRefusesSilently] {
			s.log = append(s.log, refusal)
		}

		return stepup.ErrDisabled
	}

	if at.Before(f.SignInLockedUntil) && !s.faults[signInAcceptsWhenLocked] {
		if !s.faults[signInRefusesSilently] {
			s.log = append(s.log, refusal)
		}

		return stepup.ErrLocked
	}

	return nil
}

// staleDisable reports whether the reservation a is an earlier one that a
// disable of f ended. The attempt at the upper limit set the disable and still
// passes. The caller holds the lock.
func (s *fakeStore) staleDisable(f *stepup.TOTP, a stepup.Attempt) bool {
	return f.Disabled && a.Count < stepup.TOTPDisableLimit && !s.faults[acceptIgnoresDisable]
}

// active returns the active factor of the person and true, or false when the
// person has no active factor. The caller holds the lock. A fault can leave
// two active factors, so it returns the one with the lowest ID: the order of
// a map changes from run to run, and a case must fail on each run.
func (s *fakeStore) active(personID string) (*stepup.TOTP, bool) {
	var found *stepup.TOTP

	for _, f := range s.factors {
		if f != nil && f.PersonID == personID && !f.Pending && (found == nil || f.ID < found.ID) {
			found = f
		}
	}

	return found, found != nil
}

// deleteFactor deletes the factor id and its reservations. The caller holds
// the lock.
func (s *fakeStore) deleteFactor(id string) {
	delete(s.factors, id)

	if s.faults[resetKeepsReservations] {
		return
	}

	for key, row := range s.attempts {
		if row.a.TOTPID == id {
			delete(s.attempts, key)
		}
	}
}

// deleteOthers deletes each factor of the person except the factor keep. The
// caller holds the lock.
func (s *fakeStore) deleteOthers(personID, keep string) {
	for id, f := range s.factors {
		if f.PersonID == personID && id != keep {
			s.deleteFactor(id)
		}
	}
}

// refusal returns the error of an attempt that the lock or the disable
// refuses. The caller holds the lock.
func (s *fakeStore) refusal(f *stepup.TOTP, at time.Time) error {
	if f.Disabled {
		return stepup.ErrDisabled
	}

	if at.Before(f.LockedUntil) {
		return stepup.ErrLocked
	}

	return nil
}

// count counts one attempt on f, sets the lock and the disable, and records
// the reservation. The caller holds the lock.
func (s *fakeStore) count(f *stepup.TOTP, at time.Time, e, lockout audit.Entry) stepup.Attempt {
	f.Failures++

	if f.Failures%stepup.TOTPLockLimit == 0 && !s.faults[beginNeverLocks] {
		f.LockedUntil = at.Add(stepup.TOTPLockDuration)
		s.log = append(s.log, lockout)
	}

	if f.Failures >= stepup.TOTPDisableLimit && !s.faults[beginNeverDisables] {
		f.Disabled = true
	}

	s.seq++

	a := stepup.Attempt{
		ID:        "tra-" + strconv.Itoa(s.seq),
		PersonID:  f.PersonID,
		TOTPID:    f.ID,
		Count:     f.Failures,
		At:        at,
		ExpiresAt: at.Add(stepup.ReservationTTL),
	}

	s.attempts[a.ID] = &attemptRow{a: a, consumed: false}
	s.log = append(s.log, e)

	return a
}

// beginApart checks the lock and counts in two critical sections: many calls
// pass the check.
func (s *fakeStore) beginApart(
	ctx context.Context, personID string, at time.Time, e, lockout audit.Entry,
) (stepup.Attempt, error) {
	s.mu.Lock()
	f, ok := s.active(personID)

	var err error

	if !ok {
		err = stepup.ErrNotFound
	} else {
		err = s.refusal(f, at)
	}

	if err != nil {
		s.log = append(s.log, e)
	}

	s.mu.Unlock()

	pause(ctx)

	if err != nil {
		return stepup.Attempt{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	f, ok = s.active(personID)
	if !ok {
		s.log = append(s.log, e)

		return stepup.Attempt{}, stepup.ErrNotFound
	}

	return s.count(f, at, e, lockout), nil
}

// reservation returns the record of the reservation a, with the errors of
// AcceptStep that come before the step. The caller holds the lock.
func (s *fakeStore) reservation(a stepup.Attempt, at time.Time) (*attemptRow, error) {
	row := s.attempts[a.ID]
	f := s.factors[a.TOTPID]

	if row == nil || f == nil || f.Pending || f.PersonID != a.PersonID {
		return nil, stepup.ErrNotFound
	}

	if !s.faults[acceptSkipsRecord] && !sameAttempt(row.a, a) {
		return nil, stepup.ErrNotFound
	}

	if s.staleDisable(f, a) {
		return nil, stepup.ErrDisabled
	}

	if row.consumed {
		return nil, stepup.ErrUsed
	}

	if !s.faults[acceptIgnoresExpiry] && !at.Before(row.a.ExpiresAt) {
		return nil, stepup.ErrExpired
	}

	return row, nil
}

// setStep stores the step of a good code, or returns ErrUsed. The caller
// holds the lock.
func (s *fakeStore) setStep(f *stepup.TOTP, step int64) error {
	if step <= f.LastStep {
		return stepup.ErrUsed
	}

	f.LastStep = step

	if !s.faults[acceptKeepsFailures] {
		f.Failures = 0
		f.LockedUntil = time.Time{}
		f.Disabled = false
	}

	return nil
}

// acceptApart checks a reservation in one critical section and consumes it
// in another: two calls pass the check.
func (s *fakeStore) acceptApart(ctx context.Context, a stepup.Attempt, step int64, at time.Time) error {
	s.mu.Lock()
	_, err := s.reservation(a, at)
	s.mu.Unlock()

	pause(ctx)

	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	row, ok := s.attempts[a.ID]
	f, found := s.factors[a.TOTPID]

	if !ok || row == nil || !found || f == nil {
		return stepup.ErrNotFound
	}

	row.consumed = true
	f.LastStep = max(f.LastStep, step)

	return nil
}

// acceptSignInStepRacy is the signInRacy fault: it checks the step and
// writes it in two separate locks, so two calls can both accept one step.
// It reports done=false when the check fails and the normal path must run.
func (s *fakeStore) acceptSignInStepRacy(ctx context.Context, st stepup.SignInStep) (bool, error) {
	id, step := st.TOTPID, st.Step

	s.mu.Lock()
	f, ok := s.active(st.PersonID)
	stale := ok && f != nil && f.ID == id && step > f.LastStep
	s.mu.Unlock()

	s.meet(ctx)

	if !stale {
		return false, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	stored, found := s.factors[id]
	if !found || stored == nil {
		return true, stepup.ErrNotFound
	}

	stored.LastStep = step

	return true, nil
}

// sameAttempt reports whether two reservations are the same record.
func sameAttempt(a, b stepup.Attempt) bool {
	return a.ID == b.ID && a.PersonID == b.PersonID && a.TOTPID == b.TOTPID && a.Count == b.Count &&
		a.At.Equal(b.At) && a.ExpiresAt.Equal(b.ExpiresAt)
}

// racers is the number of calls that meet waits for.
const racers = 2

// meet waits until racers calls have passed their check, so that the race
// does not depend on the schedule of the goroutines. A single call stops
// waiting after one second.
func (s *fakeStore) meet(ctx context.Context) {
	s.mu.Lock()
	s.arrived++

	if s.arrived == racers {
		close(s.met)
	}
	s.mu.Unlock()

	timer := time.NewTimer(time.Second)
	defer timer.Stop()

	select {
	case <-s.met:
	case <-timer.C:
	case <-ctx.Done():
	}
}

// pause waits one millisecond, so that a second call can pass a check that
// the first call passed.
func pause(ctx context.Context) {
	timer := time.NewTimer(time.Millisecond)
	defer timer.Stop()

	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}
