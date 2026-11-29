package mfatest_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// fault names a rule that a fake store breaks.
type fault int

const (
	// replaceKeepsOld keeps the earlier set of codes at a replace.
	replaceKeepsOld fault = iota + 1
	// replaceAnyCount accepts a set of any count.
	replaceAnyCount
	// useKeepsCode does not delete a code that a use took.
	useKeepsCode
	// useAnyPerson finds a code of another person.
	useAnyPerson
	// pendingNeverExpires reads a pending sign-in after its expiry.
	pendingNeverExpires
	// failNeverVoid counts failures and never makes the sign-in void.
	failNeverVoid
	// failCountsVoid counts a failure on a void sign-in and returns the new
	// count with ErrVoid.
	failCountsVoid
	// completeKeepsPending keeps the pending sign-in after a complete.
	completeKeepsPending
	// completeOtherPerson makes the session of another person.
	completeOtherPerson
	// completeNoEntry appends no entry at a complete.
	completeNoEntry
	// completeVoid completes a void pending sign-in.
	completeVoid
	// completeDropsOnError deletes the pending sign-in before the session
	// write, so that a failed write loses it.
	completeDropsOnError
	// pruneAll deletes each pending sign-in at a prune.
	pruneAll
	// anyScope accepts an entry of another scope.
	anyScope
	// racy runs a check and its write in two critical sections.
	racy
	// anyPerson accepts a person that does not exist.
	anyPerson
	// readDropsRow reads no pending sign-in, also one that it stores.
	readDropsRow
	// sessionUnchecked skips the checks of a session at a complete.
	sessionUnchecked
	// pendingKeyedBySecret also keys a pending sign-in by the bytes of its
	// secret, as a store that keeps the secret would.
	pendingKeyedBySecret
	// anyKind accepts a principal that is not a person.
	anyKind
)

// errNotPerson is the refusal of a write for a principal that is not a person.
var errNotPerson = fmt.Errorf("%w: %w", mfa.ErrInvalid, principal.ErrNotFound)

// fakeStore is an in-memory store of the ports of the suite.
type fakeStore struct {
	mfatest.Store

	codes    map[string]map[mfa.Digest]bool
	pending  map[mfa.Digest]*mfa.Pending
	sessions map[string]session.Session
	digests  map[session.Digest]string
	disabled map[string]bool
	persons  map[string]bool
	faults   map[fault]bool
	// nextCheck closes at the next check of a racy call.
	nextCheck chan struct{}
	log       []audit.Entry
	mu        sync.Mutex
}

// newFakeStore returns a store that breaks the rules of faults, and no
// other.
func newFakeStore(faults ...fault) *fakeStore {
	broken := make(map[fault]bool, len(faults))
	for _, f := range faults {
		broken[f] = true
	}

	return &fakeStore{
		Store:     nil,
		codes:     map[string]map[mfa.Digest]bool{},
		pending:   map[mfa.Digest]*mfa.Pending{},
		sessions:  map[string]session.Session{},
		digests:   map[session.Digest]string{},
		disabled:  map[string]bool{},
		persons:   map[string]bool{},
		faults:    broken,
		nextCheck: nil,
		log:       nil,
		mu:        sync.Mutex{},
	}
}

func (s *fakeStore) CreatePrincipal(_ context.Context, p principal.Principal, _ audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Only a person holds a second factor, unless the fault lifts the rule.
	s.persons[p.ID] = p.Kind == principal.KindPerson || s.faults[anyKind]

	return nil
}

func (s *fakeStore) DisablePrincipal(_ context.Context, id string, _ audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.disabled[id] = true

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

func (s *fakeStore) ReplaceRecoveryCodes(_ context.Context, personID string, ds []mfa.Digest, e audit.Entry) error {
	if err := s.checkEntry(e); err != nil {
		return err
	}

	if !s.hasPerson(personID) {
		s.appendLog(e)

		return errNotPerson
	}

	if !s.faults[replaceAnyCount] {
		distinct := map[mfa.Digest]bool{}
		for _, d := range ds {
			distinct[d] = true
		}

		if len(ds) != mfa.RecoveryCodeCount || len(distinct) != len(ds) {
			return mfa.ErrInvalid
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	set := map[mfa.Digest]bool{}
	if s.faults[replaceKeepsOld] && s.codes[personID] != nil {
		set = s.codes[personID]
	}

	for _, d := range ds {
		set[d] = true
	}

	s.codes[personID] = set
	s.log = append(s.log, e)

	return nil
}

func (s *fakeStore) UseRecoveryCode(ctx context.Context, personID string, d mfa.Digest, e audit.Entry) (int, error) {
	if err := s.checkEntry(e); err != nil {
		return 0, err
	}

	if !s.hasPerson(personID) {
		s.appendLog(e)

		return 0, errNotPerson
	}

	if s.faults[racy] {
		return s.useApart(ctx, personID, d, e)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	owner := personID

	if s.faults[useAnyPerson] {
		for p, set := range s.codes {
			if set[d] {
				owner = p
			}
		}
	}

	if !s.codes[owner][d] {
		return 0, mfa.ErrNotFound
	}

	if !s.faults[useKeepsCode] {
		delete(s.codes[owner], d)
	}

	s.log = append(s.log, e)

	return len(s.codes[owner]), nil
}

func (s *fakeStore) RecoveryCodesLeft(_ context.Context, personID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.codes[personID]), nil
}

func (s *fakeStore) CreatePending(_ context.Context, p mfa.Pending, d mfa.Digest) error {
	if err := p.Validate(); err != nil {
		return err
	}

	if !s.hasPerson(p.PersonID) {
		return errNotPerson
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.pending[d] != nil {
		return mfa.ErrAlreadyExists
	}

	s.pending[d] = &p

	if s.faults[pendingKeyedBySecret] {
		var secretKey mfa.Digest

		// The suite makes the secret of the pending sign-in psi-<n> from n.
		copy(secretKey[:], "pending-secret-"+strings.TrimPrefix(p.ID, mfa.PendingIDPrefix))
		s.pending[secretKey] = &p
	}

	return nil
}

func (s *fakeStore) PendingByDigest(_ context.Context, d mfa.Digest, at time.Time) (mfa.Pending, error) {
	if s.faults[readDropsRow] {
		return mfa.Pending{}, mfa.ErrNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	row, ok := s.live(d, at)
	if !ok {
		return mfa.Pending{}, mfa.ErrNotFound
	}

	if void(*row) {
		return mfa.Pending{}, mfa.ErrVoid
	}

	return *row, nil
}

func (s *fakeStore) FailPending(ctx context.Context, d mfa.Digest, at time.Time) (int, error) {
	if s.faults[racy] {
		return s.failApart(ctx, d, at)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	row, ok := s.live(d, at)
	if !ok {
		return 0, mfa.ErrNotFound
	}

	if void(*row) {
		if s.faults[failCountsVoid] {
			row.Failures++

			return row.Failures, mfa.ErrVoid
		}

		return 0, mfa.ErrVoid
	}

	row.Failures++

	if s.faults[failNeverVoid] && row.Failures >= mfa.PendingMaxFailures {
		row.Failures = mfa.PendingMaxFailures - 1
	}

	return row.Failures, nil
}

func (s *fakeStore) CompletePending(
	ctx context.Context, d mfa.Digest, at time.Time, c mfa.Completion,
) (mfa.Pending, error) {
	if err := s.checkEntry(c.Entry()); err != nil {
		return mfa.Pending{}, err
	}

	if s.faults[racy] {
		return s.completeApart(ctx, d, at, c)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	row, ok := s.live(d, at)
	if !ok {
		return mfa.Pending{}, mfa.ErrNotFound
	}

	if void(*row) && !s.faults[completeVoid] {
		return mfa.Pending{}, mfa.ErrVoid
	}

	p := *row

	if s.faults[completeDropsOnError] {
		delete(s.pending, d)
	}

	if refused := s.checkSession(p, c); refused != nil {
		return mfa.Pending{}, refused
	}

	s.sessions[c.Session().ID] = c.Session()
	s.digests[c.Digest()] = c.Session().ID

	if !s.faults[completeKeepsPending] {
		delete(s.pending, d)
	}

	if !s.faults[completeNoEntry] {
		s.log = append(s.log, c.Entry())
	}

	return p, nil
}

func (s *fakeStore) PrunePending(_ context.Context, at time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var n int64

	for d, row := range s.pending {
		if s.faults[pruneAll] || !at.Before(row.ExpiresAt) {
			delete(s.pending, d)

			n++
		}
	}

	return n, nil
}

func (s *fakeStore) CreateSession(_ context.Context, ss session.Session, d session.Digest, _ audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, taken := s.sessions[ss.ID]; taken {
		return session.ErrAlreadyExists
	}

	s.sessions[ss.ID] = ss
	s.digests[d] = ss.ID

	return nil
}

func (s *fakeStore) GetSession(_ context.Context, id string) (session.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	ss, ok := s.sessions[id]
	if !ok {
		return session.Session{}, session.ErrNotFound
	}

	return ss, nil
}

func (s *fakeStore) GetSessionByDigest(_ context.Context, d session.Digest) (session.Match, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	id, ok := s.digests[d]
	if !ok {
		return session.Match{}, session.ErrNotFound
	}

	var m session.Match

	m.Session = s.sessions[id]
	m.Digest = d

	return m, nil
}

// appendLog appends e to the log, as the record of a denial.
func (s *fakeStore) appendLog(e audit.Entry) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.log = append(s.log, e)
}

// hasPerson reports whether the person was created.
func (s *fakeStore) hasPerson(id string) bool {
	if s.faults[anyPerson] {
		return true
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.persons[id]
}

// checkEntry returns the error of an entry that the log refuses.
func (s *fakeStore) checkEntry(e audit.Entry) error {
	if s.faults[anyScope] {
		return nil
	}

	if err := e.Validate(); err != nil {
		return err
	}

	if e.Namespace != audit.ServerScope {
		return audit.ErrInvalidEntry
	}

	return nil
}

// live returns the pending sign-in d and true, or false when the store has
// no pending sign-in d or it expired. A void sign-in comes back with true:
// the caller checks it with void. The caller holds the lock.
func (s *fakeStore) live(d mfa.Digest, at time.Time) (*mfa.Pending, bool) {
	row, ok := s.pending[d]
	if !ok || row == nil || (!s.faults[pendingNeverExpires] && !at.Before(row.ExpiresAt)) {
		return nil, false
	}

	return row, true
}

// void reports whether the pending sign-in has too many failures.
func void(p mfa.Pending) bool {
	return p.Failures >= mfa.PendingMaxFailures
}

// useApart is a use of a code that checks in one critical section and writes
// in another: two calls pass the check.
func (s *fakeStore) useApart(ctx context.Context, personID string, d mfa.Digest, e audit.Entry) (int, error) {
	s.mu.Lock()
	found := s.codes[personID][d]
	next := s.checked()
	s.mu.Unlock()

	pause(ctx, next)

	if !found {
		return 0, mfa.ErrNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.codes[personID], d)
	s.log = append(s.log, e)

	return len(s.codes[personID]), nil
}

// failApart is a failure that checks in one critical section and counts in
// another: many calls pass the check.
func (s *fakeStore) failApart(ctx context.Context, d mfa.Digest, at time.Time) (int, error) {
	s.mu.Lock()

	var err error

	if row, ok := s.live(d, at); !ok {
		err = mfa.ErrNotFound
	} else if void(*row) {
		err = mfa.ErrVoid
	}

	next := s.checked()
	s.mu.Unlock()

	pause(ctx, next)

	if err != nil {
		return 0, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	row, ok := s.pending[d]
	if !ok || row == nil {
		return 0, mfa.ErrNotFound
	}

	row.Failures++

	return row.Failures, nil
}

// completeApart is a complete that checks the pending sign-in in one critical
// section and writes the session in another: two calls pass the check.
func (s *fakeStore) completeApart(
	ctx context.Context, d mfa.Digest, at time.Time, c mfa.Completion,
) (mfa.Pending, error) {
	s.mu.Lock()

	var (
		p   mfa.Pending
		err error
	)

	if row, ok := s.live(d, at); !ok {
		err = mfa.ErrNotFound
	} else if void(*row) {
		err = mfa.ErrVoid
	} else {
		p = *row
	}

	next := s.checked()
	s.mu.Unlock()

	pause(ctx, next)

	if err != nil {
		return mfa.Pending{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if refused := s.checkSession(p, c); refused != nil {
		return mfa.Pending{}, refused
	}

	s.sessions[c.Session().ID] = c.Session()
	s.digests[c.Digest()] = c.Session().ID
	delete(s.pending, d)
	s.log = append(s.log, c.Entry())

	return p, nil
}

// checkSession returns the error of a session that CreateSession refuses.
func (s *fakeStore) checkSession(p mfa.Pending, c mfa.Completion) error {
	ss := c.Session()

	if ss.PrincipalID != p.PersonID && !s.faults[completeOtherPerson] {
		return mfa.ErrInvalid
	}

	if err := ss.Validate(); err != nil && !s.faults[sessionUnchecked] {
		return err
	}

	if _, taken := s.sessions[ss.ID]; taken {
		return session.ErrAlreadyExists
	}

	if _, taken := s.digests[c.Digest()]; taken {
		return session.ErrAlreadyExists
	}

	if s.disabled[ss.PrincipalID] {
		return session.ErrPrincipalDisabled
	}

	return nil
}

// checked records the check of a racy call and returns a channel that closes
// at the next check. The caller holds s.mu.
func (s *fakeStore) checked() <-chan struct{} {
	if s.nextCheck != nil {
		close(s.nextCheck)
	}

	s.nextCheck = make(chan struct{})

	return s.nextCheck
}

// pause waits until the next racy call has passed its check, so that each
// call checks before the call before it writes. The last call of a race waits
// for the limit of 100 milliseconds.
func pause(ctx context.Context, next <-chan struct{}) {
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()

	select {
	case <-next:
	case <-timer.C:
	case <-ctx.Done():
	}
}
