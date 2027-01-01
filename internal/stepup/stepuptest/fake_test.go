package stepuptest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// totpFake selects the mutation that the store of a child process has.
const totpFake = "OPENDUSTPAN_TOTPSTORE_FAKE"

var (
	errNotUsed  = errors.New("not used")
	errInjected = errors.New("append failed on purpose")
)

// validID is the rule of the fake for a person ID, a factor ID and a
// reservation ID.
var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// fakeFactor is an active factor with the sign-in counters, which the
// stepup.TOTP value does not show.
type fakeFactor struct {
	stepup.TOTP

	signFailures    int
	signLockedUntil time.Time
}

// fakeReservation is the record of one reserved attempt.
type fakeReservation struct {
	attempt  stepup.Attempt
	consumed bool
}

// fakeTOTPStore is an in-memory store with the rules of stepup.TOTPStore. A
// mutation name in mut breaks one rule, so that a test can show that a case
// needs the rule. With an empty mut the store has every rule.
type fakeTOTPStore struct {
	mut            string
	mu             sync.Mutex
	principals     map[string]principal.Principal
	active         map[string]*fakeFactor
	pending        map[string]stepup.TOTP
	reservations   map[string]*fakeReservation
	entries        []audit.Entry
	failAppend     map[string]bool
	generations    map[string]uint64
	reservationSeq int
}

func newFakeTOTPStore(mut string) *fakeTOTPStore {
	s := new(fakeTOTPStore)
	s.mut = mut
	s.principals = make(map[string]principal.Principal)
	s.active = make(map[string]*fakeFactor)
	s.pending = make(map[string]stepup.TOTP)
	s.reservations = make(map[string]*fakeReservation)
	s.failAppend = make(map[string]bool)
	s.generations = make(map[string]uint64)
	return s
}

// FailAppendOf makes the next append of an entry about object fail.
func (s *fakeTOTPStore) FailAppendOf(object string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failAppend[object] = true
}

func (s *fakeTOTPStore) EnrollTOTP(
	_ context.Context, f stepup.TOTP, e, refusalEntry audit.Entry,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := entryErr(e); err != nil {
		return err
	}
	if err := entryErr(refusalEntry); err != nil {
		return err
	}
	if err := s.requirePerson(f.PersonID); err != nil {
		if s.is("enroll-no-entry") {
			return err
		}
		s.appendEntry(refusalEntry)
		return err
	}
	if err := s.checkEnroll(f); err != nil {
		s.appendEntry(refusalEntry)
		return err
	}
	if !s.is("keep-caller-sealed") {
		f.Sealed = bytes.Clone(f.Sealed)
	}
	if s.is("enroll-replaces-active") {
		delete(s.active, f.PersonID)
	}
	s.pending[f.PersonID] = f
	s.appendEntry(e)
	return nil
}

func (s *fakeTOTPStore) ConfirmTOTP(
	_ context.Context, r stepup.TOTPConfirm, e, refusalEntry audit.Entry,
) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p, err := s.confirmInput(r, e, refusalEntry)
	if err != nil {
		return 0, err
	}

	if r.Generation != 0 && r.Generation != s.generations[r.PersonID]+1 && !s.is("confirm-any-generation") {
		return 0, session.ErrGenerationChanged
	}

	if !s.is("confirm-forgets-step") {
		p.LastStep = r.Step
	}

	p.Pending = false
	delete(s.pending, r.PersonID)
	s.forgetReservations(r.PersonID)

	next := new(fakeFactor)
	next.TOTP = p
	s.active[r.PersonID] = next

	if !s.is("confirm-no-entry") {
		s.appendEntry(e)
	}

	if !s.is("confirm-no-bump") {
		s.generations[r.PersonID]++
	}

	return s.generations[r.PersonID] + 1, nil
}

func (s *fakeTOTPStore) PendingTOTP(_ context.Context, personID string) (stepup.TOTP, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pending[personID]
	if !ok {
		return stepup.TOTP{}, stepup.ErrNotFound
	}
	p.Sealed = bytes.Clone(p.Sealed)
	return p, nil
}

func (s *fakeTOTPStore) TOTP(_ context.Context, personID string) (stepup.TOTP, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.active[personID]
	if !ok {
		if p, pendingOK := s.pending[personID]; pendingOK && s.is("totp-returns-pending") {
			return p, nil
		}
		return stepup.TOTP{}, stepup.ErrNotFound
	}
	out := f.TOTP
	if !s.is("return-aliases-sealed") {
		out.Sealed = bytes.Clone(out.Sealed)
	}
	return out, nil
}

func (s *fakeTOTPStore) BeginTOTPAttempt(
	_ context.Context,
	personID string,
	at time.Time,
	e, lockout audit.Entry,
) (stepup.Attempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := []audit.Entry{e, lockout}
	if s.is("begin-lockout-unchecked") {
		entries = entries[:1]
	}
	if err := s.gate(e, entries, personID); err != nil {
		return stepup.Attempt{}, err
	}
	f, ok := s.active[personID]
	if !ok {
		s.appendEntry(e)
		return stepup.Attempt{}, fmt.Errorf("%w: no active factor", stepup.ErrNotFound)
	}
	if err := s.beginRefusal(f, at, e); err != nil {
		return stepup.Attempt{}, err
	}
	s.pause("begin-race")
	return s.reserve(f, at, e, lockout)
}

func (s *fakeTOTPStore) AcceptStep(
	_ context.Context,
	a stepup.Attempt,
	step int64,
	at time.Time,
	refusal audit.Entry,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.is("accept-entry-late") {
		if r, ok := s.reservations[a.ID]; ok {
			r.consumed = true
		}
	}
	if err := s.gate(refusal, []audit.Entry{refusal}, a.PersonID, a.TOTPID); err != nil {
		return err
	}
	r, f, err := s.findReservation(a)
	if err != nil {
		return s.refuse(refusal, err)
	}
	if err := s.acceptRefusal(r, f, step, at); err != nil {
		return s.refuse(refusal, err)
	}
	s.pause("accept-race")
	r.consumed = !s.is("accept-no-consume")
	f.LastStep = step
	if !s.is("accept-keeps-count") {
		f.Failures = 0
	}
	f.LockedUntil = time.Time{}
	return nil
}

func (s *fakeTOTPStore) AcceptSignInStep(
	_ context.Context,
	r stepup.TOTPRef,
	step int64,
	at time.Time,
	refusal audit.Entry,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := []audit.Entry{refusal}
	if s.is("signin-foreign-ok") {
		entries = nil
	}
	if err := s.gate(refusal, entries, r.PersonID, r.ID); err != nil {
		return err
	}
	f, err := s.signInFactor(r.PersonID, r.ID)
	if err != nil {
		return s.refuse(refusal, err)
	}
	if err := s.signInRefusal(f, step, at); err != nil {
		return s.refuse(refusal, err)
	}
	s.pause("signin-race")
	if !s.is("signin-no-set-step") {
		f.LastStep = step
	}
	if !s.is("signin-success-keeps-count") {
		f.signFailures = 0
	}
	if s.is("signin-success-resets-stepup") {
		f.Failures = 0
	}
	return nil
}

func (s *fakeTOTPStore) FailSignInStep(
	_ context.Context,
	r stepup.TOTPRef,
	at time.Time,
	refusal, lockout audit.Entry,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.is("fail-entry-late") {
		if f, ok := s.active[r.PersonID]; ok {
			f.signFailures++
			if f.signFailures >= stepup.TOTPSignInMaxFailures {
				f.signLockedUntil = at.Add(stepup.TOTPLockDuration)
			}
		}
	}
	if err := s.gate(refusal, []audit.Entry{refusal, lockout}, r.PersonID, r.ID); err != nil {
		return err
	}
	f, err := s.failFactor(r.PersonID, r.ID)
	if err != nil {
		return s.refuse(refusal, err)
	}
	if s.locked(f.signLockedUntil, at, "never") {
		if s.is("fail-locked-extends") {
			f.signFailures++
			f.signLockedUntil = at.Add(stepup.TOTPLockDuration)
		}
		return s.refuse(refusal, stepup.ErrLocked)
	}
	if err := s.countFail(f, at, lockout); err != nil {
		return err
	}
	if !s.is("fail-no-count-entry") {
		s.appendEntry(refusal)
	}
	return nil
}

func (s *fakeTOTPStore) RemoveTOTP(
	_ context.Context, r stepup.TOTPRemoval, e, refusalEntry audit.Entry,
) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.removeInput(r, e, refusalEntry); err != nil {
		return 0, err
	}

	if r.Generation != 0 && r.Generation != s.generations[r.PersonID]+1 && !s.is("remove-any-generation") {
		return 0, session.ErrGenerationChanged
	}

	delete(s.active, r.PersonID)
	s.forgetReservations(r.PersonID)

	if !s.is("remove-keeps-pending") {
		delete(s.pending, r.PersonID)
	}

	s.appendEntry(e)

	if !s.is("remove-no-bump") {
		s.generations[r.PersonID]++
	}

	return s.generations[r.PersonID] + 1, nil
}

func (s *fakeTOTPStore) ResetTOTP(
	_ context.Context, personID string, e, refusalEntry audit.Entry,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := entryErr(e); err != nil {
		return err
	}
	if err := entryErr(refusalEntry); err != nil {
		return err
	}
	if !s.idOK(personID) && !s.is("reset-id-unchecked") {
		s.appendEntry(refusalEntry)
		return fmt.Errorf("%w: person ID %q", stepup.ErrInvalid, personID)
	}
	if !s.is("reset-no-delete") {
		delete(s.active, personID)
		delete(s.pending, personID)
		s.forgetReservations(personID)
	}
	s.appendEntry(e)
	return nil
}

func (s *fakeTOTPStore) Append(_ context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if err := e.Validate(); err != nil {
		return audit.Entry{}, err
	}
	if e.Namespace != fence.Namespace {
		return audit.Entry{}, fmt.Errorf(
			"%w: entry names %q, fence names %q",
			audit.ErrInvalidEntry,
			e.Namespace,
			fence.Namespace,
		)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e.Sequence = int64(len(s.entries) + 1)
	s.entries = append(s.entries, e)
	return e, nil
}

func (s *fakeTOTPStore) List(_ context.Context, ns namespace.Name, page audit.Page) (audit.Listing, error) {
	p, err := page.Normalized()
	if err != nil {
		return audit.Listing{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	matched := make([]audit.Entry, 0, len(s.entries))
	for i := range slices.Backward(s.entries) {
		e := s.entries[i]
		if e.Namespace != ns || (p.Before > 0 && e.Sequence >= p.Before) {
			continue
		}
		matched = append(matched, e)
	}
	more := len(matched) > p.Size
	if more {
		matched = matched[:p.Size]
	}
	return audit.Listing{Entries: matched, More: more}, nil
}

func (s *fakeTOTPStore) Check(_ context.Context, ns namespace.Name) (audit.CheckResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var checked int64
	for i := range s.entries {
		if s.entries[i].Namespace == ns {
			checked++
		}
	}
	var r audit.CheckResult
	r.Checked = checked
	r.Unchained = checked
	r.Valid = true
	return r, nil
}

func (s *fakeTOTPStore) CreatePrincipal(_ context.Context, p principal.Principal, e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.principals[p.ID]; ok {
		return fmt.Errorf("create principal %q: %w", p.ID, principal.ErrAlreadyExists)
	}
	s.principals[p.ID] = p
	s.appendEntry(e)
	return nil
}

func (s *fakeTOTPStore) GetPrincipal(_ context.Context, id string) (principal.Principal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.principals[id]
	if !ok {
		return principal.Principal{}, principal.ErrNotFound
	}
	return p, nil
}

func (s *fakeTOTPStore) GetPrincipalBySubject(_ context.Context, subject string) (principal.Principal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.principals {
		if s.principals[id].Subject == subject {
			return s.principals[id], nil
		}
	}
	return principal.Principal{}, principal.ErrNotFound
}

func (s *fakeTOTPStore) ListPrincipals(
	_ context.Context,
	_ principal.Query,
	_ principal.Kind,
	_ principal.Source,
) ([]principal.Principal, int64, error) {
	return nil, 0, nil
}

func (s *fakeTOTPStore) UpdatePrincipal(context.Context, principal.Principal, audit.Entry) error {
	return errNotUsed
}

func (s *fakeTOTPStore) DeletePrincipal(context.Context, string, audit.Entry) error {
	return errNotUsed
}

func (s *fakeTOTPStore) EnablePrincipal(context.Context, string, audit.Entry) error {
	return errNotUsed
}

func (s *fakeTOTPStore) DisablePrincipal(context.Context, string, audit.Entry) error {
	return errNotUsed
}

// confirmInput checks the entries, the step and the pending factor of r.
func (s *fakeTOTPStore) confirmInput(
	r stepup.TOTPConfirm, e, refusalEntry audit.Entry,
) (stepup.TOTP, error) {
	if err := entryErr(e); err != nil {
		return stepup.TOTP{}, err
	}

	if err := entryErr(refusalEntry); err != nil {
		return stepup.TOTP{}, err
	}

	if r.Step < 1 && !s.is("confirm-any-step") {
		s.appendEntry(refusalEntry)

		return stepup.TOTP{}, fmt.Errorf("%w: the step %d", stepup.ErrInvalid, r.Step)
	}

	p, ok := s.pending[r.PersonID]
	if !ok || (p.ID != r.ID && !s.is("confirm-any-pending")) {
		s.appendEntry(refusalEntry)

		return stepup.TOTP{}, fmt.Errorf("%w: no pending factor %q", stepup.ErrNotFound, r.ID)
	}

	expired := r.At.After(p.PendingUntil)
	if s.is("confirm-expiry-inclusive") {
		expired = !r.At.Before(p.PendingUntil)
	}

	if expired {
		s.appendEntry(refusalEntry)

		return stepup.TOTP{}, fmt.Errorf("%w: the pending factor %q", stepup.ErrExpired, r.ID)
	}

	return p, nil
}

// removeInput checks the entries, the IDs and the active factor of r.
func (s *fakeTOTPStore) removeInput(r stepup.TOTPRemoval, e, refusalEntry audit.Entry) error {
	if err := errors.Join(entryErr(e), entryErr(refusalEntry)); err != nil {
		return err
	}

	if (!s.idOK(r.PersonID) || !s.idOK(r.ID)) && !s.is("remove-id-unchecked") {
		s.appendEntry(refusalEntry)

		return fmt.Errorf("%w: person ID %q", stepup.ErrInvalid, r.PersonID)
	}

	f := s.active[r.PersonID]
	if f == nil || (f.ID != r.ID && !s.is("remove-any-factor")) {
		s.appendEntry(refusalEntry)

		return stepup.ErrNotFound
	}

	return nil
}

func (s *fakeTOTPStore) is(mutation string) bool { return s.mut == mutation }

// pause lets the other calls run between a check and its write.
func (s *fakeTOTPStore) pause(mutation string) {
	if !s.is(mutation) {
		return
	}
	s.mu.Unlock()
	window := time.NewTimer(2 * time.Millisecond)
	<-window.C
	s.mu.Lock()
}

// record appends e in the transaction of the caller. The caller holds mu.
func (s *fakeTOTPStore) record(e audit.Entry) error {
	if s.failAppend[e.Object] {
		delete(s.failAppend, e.Object)
		return errInjected
	}
	s.appendEntry(e)
	return nil
}

// refuse appends the refusal entry and returns err.
func (s *fakeTOTPStore) refuse(e audit.Entry, err error) error {
	if !s.is("refusal-no-entry") {
		s.appendEntry(e)
	}
	return err
}

func (s *fakeTOTPStore) idOK(id string) bool {
	return s.is("id-unchecked") || validID.MatchString(id)
}

// gate checks the entries and the IDs of a call, in this order, and appends
// refusal for an ID that is not valid.
func (s *fakeTOTPStore) gate(refusal audit.Entry, entries []audit.Entry, ids ...string) error {
	checkEntries := func() error {
		for i := range entries {
			if err := entryErr(entries[i]); err != nil {
				return err
			}
		}
		return nil
	}
	checkIDs := func() error {
		for _, id := range ids {
			if !s.idOK(id) {
				return s.refuse(refusal, fmt.Errorf("%w: id %q", stepup.ErrInvalid, id))
			}
		}
		return nil
	}
	if s.is("id-before-entry") {
		if err := checkIDs(); err != nil {
			return err
		}
		return checkEntries()
	}
	if err := checkEntries(); err != nil {
		return err
	}
	return checkIDs()
}

func (s *fakeTOTPStore) checkEnroll(f stepup.TOTP) error {
	if !s.is("enroll-no-validate") && !validNewTOTP(f) {
		return fmt.Errorf("%w: a field of the factor is empty or the factor is not pending", stepup.ErrInvalid)
	}
	if s.is("enroll-id-reuse") {
		return nil
	}
	if s.activeHasID(f.ID) || s.pendingHasID(f.ID) {
		return fmt.Errorf("%w: the factor ID %q is in use", stepup.ErrInvalid, f.ID)
	}
	return nil
}

// validNewTOTP reports whether f is a new pending factor with no counter, lock
// or disable.
func validNewTOTP(f stepup.TOTP) bool {
	return f.ID != "" && len(f.Sealed) > 0 && len(f.Sealed) <= 4096 && f.Pending &&
		!f.PendingUntil.IsZero() && f.PersonID != "" && f.LastStep == 0 && f.Failures == 0 &&
		f.LockedUntil.IsZero() && !f.Disabled
}

// activeHasID reports whether an active factor has the ID id.
func (s *fakeTOTPStore) activeHasID(id string) bool {
	for _, a := range s.active {
		if a.ID == id {
			return true
		}
	}
	return false
}

// pendingHasID reports whether a pending factor has the ID id.
func (s *fakeTOTPStore) pendingHasID(id string) bool {
	for personID := range s.pending {
		if s.pending[personID].ID == id {
			return true
		}
	}
	return false
}

func (s *fakeTOTPStore) requirePerson(id string) error {
	if s.is("no-exist") {
		return nil
	}
	p, ok := s.principals[id]
	if !ok {
		return fmt.Errorf("%w: %w: %s", stepup.ErrInvalid, principal.ErrNotFound, id)
	}
	if p.Kind != principal.KindPerson && !s.is("no-kind") {
		return fmt.Errorf(
			"%w: %w: the principal is a %s, not a person",
			stepup.ErrInvalid,
			principal.ErrNotFound,
			p.Kind,
		)
	}
	return nil
}

// forgetReservations ends the reservations of a person.
func (s *fakeTOTPStore) forgetReservations(personID string) {
	if s.is("stale-reservation-ok") {
		return
	}
	for id, r := range s.reservations {
		if r.attempt.PersonID == personID {
			delete(s.reservations, id)
		}
	}
}

// beginRefusal returns the refusal of an attempt for a disabled or a locked
// factor.
func (s *fakeTOTPStore) beginRefusal(f *fakeFactor, at time.Time, e audit.Entry) error {
	var err error
	switch {
	case f.Disabled && !s.is("begin-disable-ignored"):
		err = stepup.ErrDisabled
	case s.locked(f.LockedUntil, at, "lock-end-inclusive") && !s.is("begin-lock-ignored"):
		err = stepup.ErrLocked
	default:
		return nil
	}
	if s.is("begin-counts-refused") {
		f.Failures++
	}
	s.appendEntry(e)
	return err
}

// locked reports a lock until the time until at the time at. A mutation makes
// the end of the lock part of the lock.
func (s *fakeTOTPStore) locked(until, at time.Time, inclusive string) bool {
	if until.IsZero() {
		return false
	}
	if s.is(inclusive) {
		return !at.After(until)
	}
	return at.Before(until)
}

func (s *fakeTOTPStore) reserve(f *fakeFactor, at time.Time, e, lockout audit.Entry) (stepup.Attempt, error) {
	if !s.is("begin-no-count") {
		f.Failures++
	}
	s.reservationSeq++
	id := fmt.Sprintf("tra-%d", s.reservationSeq)
	if s.is("begin-same-id") {
		id = "tra-1"
	}
	var a stepup.Attempt
	a.ID = id
	a.PersonID = f.PersonID
	a.TOTPID = f.ID
	a.Count = f.Failures
	a.At = at
	a.ExpiresAt = at.Add(stepup.ReservationTTL)
	r := new(fakeReservation)
	r.attempt = a
	s.reservations[id] = r
	s.appendEntry(e)
	if f.Failures%stepup.TOTPLockLimit == 0 && !s.is("no-lock") {
		f.LockedUntil = at.Add(stepup.TOTPLockDuration)
		if err := s.record(lockout); err != nil {
			return stepup.Attempt{}, err
		}
	}
	if f.Failures >= stepup.TOTPDisableLimit && !s.is("no-disable") {
		f.Disabled = true
	}
	return a, nil
}

// findReservation returns the record that a names and the active factor of
// its person.
func (s *fakeTOTPStore) findReservation(a stepup.Attempt) (*fakeReservation, *fakeFactor, error) {
	r, ok := s.reservations[a.ID]
	if !ok || !s.is("accept-trusts-id") && !sameAttempt(r.attempt, a) {
		return nil, nil, fmt.Errorf("%w: no such reservation", stepup.ErrNotFound)
	}
	f, ok := s.active[r.attempt.PersonID]
	if !ok || (f.ID != r.attempt.TOTPID && !s.is("stale-reservation-ok")) {
		return nil, nil, fmt.Errorf("%w: the factor is not active", stepup.ErrNotFound)
	}
	return r, f, nil
}

// reservationRefusal returns ErrUsed for a consumed reservation and
// ErrExpired for an expired one.
func (s *fakeTOTPStore) reservationRefusal(r *fakeReservation, at time.Time) error {
	if r.consumed && !s.is("accept-ignores-consumed") {
		return stepup.ErrUsed
	}
	if !at.Before(r.attempt.ExpiresAt) && !s.is("accept-ignores-expiry") {
		return stepup.ErrExpired
	}
	return nil
}

// acceptRefusal returns the refusal of an accept for a reservation that is
// found.
func (s *fakeTOTPStore) acceptRefusal(r *fakeReservation, f *fakeFactor, step int64, at time.Time) error {
	// A disabled factor comes first, so any reservation of it gets ErrDisabled.
	// The mutation "disabled-checked-last" puts the check after the
	// reservation state, as a store that checks the state first does.
	if f.Disabled && !s.is("disabled-accept-ok") && !s.is("disabled-checked-last") {
		return stepup.ErrDisabled
	}
	if err := s.reservationRefusal(r, at); err != nil {
		return err
	}
	if f.Disabled && !s.is("disabled-accept-ok") {
		return stepup.ErrDisabled
	}
	notHigher := step <= f.LastStep
	if s.is("accept-earlier-ok") {
		notHigher = step == f.LastStep
	}
	if notHigher {
		r.consumed = true
		if s.is("accept-not-higher-resets") {
			f.Failures = 0
		}
		return stepup.ErrUsed
	}
	if s.is("accept-refuses-locked") && s.locked(f.LockedUntil, at, "never") {
		return stepup.ErrLocked
	}
	return nil
}

// signInFactor returns the active factor totpID of the person.
func (s *fakeTOTPStore) signInFactor(personID, totpID string) (*fakeFactor, error) {
	f, ok := s.active[personID]
	if !ok || (f.ID != totpID && !s.is("signin-no-active-check")) {
		return nil, fmt.Errorf("%w: the factor is not active", stepup.ErrNotFound)
	}
	return f, nil
}

func (s *fakeTOTPStore) signInRefusal(f *fakeFactor, step int64, at time.Time) error {
	if f.Disabled && !s.is("signin-disabled-ok") {
		return stepup.ErrDisabled
	}
	if s.locked(f.signLockedUntil, at, "signin-lock-end-inclusive") && !s.is("signin-locked-ok") {
		return stepup.ErrLocked
	}
	notHigher := step <= f.LastStep
	if s.is("signin-equal-ok") {
		notHigher = step < f.LastStep
	}
	if notHigher {
		return stepup.ErrUsed
	}
	return nil
}

func (s *fakeTOTPStore) failFactor(personID, totpID string) (*fakeFactor, error) {
	f, ok := s.active[personID]
	if !ok || (f.ID != totpID && !s.is("fail-no-active-check")) {
		return nil, fmt.Errorf("%w: the factor is not active", stepup.ErrNotFound)
	}
	return f, nil
}

// countFail counts one failed sign-in check, and sets the lock with the
// lockout entry at the limit. A failed append rolls the count and the lock
// back.
func (s *fakeTOTPStore) countFail(f *fakeFactor, at time.Time, lockout audit.Entry) error {
	before := *f
	f.signFailures++
	if s.is("signin-counts-stepup") {
		f.Failures++
	}
	limit := stepup.TOTPSignInMaxFailures
	if s.is("signin-lock-six") {
		limit++
	}
	if f.signFailures < limit {
		return nil
	}
	f.signLockedUntil = at.Add(stepup.TOTPLockDuration)
	if err := s.record(lockout); err != nil {
		if !s.is("fail-no-rollback") {
			*f = before
		}
		return err
	}
	return nil
}

// appendEntry appends e. The caller holds mu.
func (s *fakeTOTPStore) appendEntry(e audit.Entry) {
	e.Sequence = int64(len(s.entries) + 1)
	s.entries = append(s.entries, e)
}

func entryErr(e audit.Entry) error {
	if err := e.Validate(); err != nil {
		return err
	}
	if e.Namespace != audit.ServerScope {
		return fmt.Errorf("%w: entry names %q, want the server scope", audit.ErrInvalidEntry, e.Namespace)
	}
	return nil
}

func sameAttempt(x, y stepup.Attempt) bool {
	return x.ID == y.ID && x.PersonID == y.PersonID && x.TOTPID == y.TOTPID && x.Count == y.Count &&
		x.At.Equal(y.At) && x.ExpiresAt.Equal(y.ExpiresAt)
}
