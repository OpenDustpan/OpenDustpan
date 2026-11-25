package mfatest_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

// faults names the rules that a fake store breaks. The zero value breaks
// none.
type faults struct {
	// replaceKeepsOld keeps the earlier set of codes at a replace.
	replaceKeepsOld bool
	// replaceAnyCount accepts a set of any count.
	replaceAnyCount bool
	// useKeepsCode does not delete a code that a use took.
	useKeepsCode bool
	// useAnyPerson finds a code of another person.
	useAnyPerson bool
	// pendingNeverExpires reads a pending sign-in after its expiry.
	pendingNeverExpires bool
	// failNeverVoid counts failures and never makes the sign-in void.
	failNeverVoid bool
	// failVoidCounts counts a failure of a void sign-in.
	failVoidCounts bool
	// completeKeepsPending keeps the pending sign-in after a complete.
	completeKeepsPending bool
	// completeOtherPerson makes the session of another person.
	completeOtherPerson bool
	// completeNoEntry appends no entry at a complete.
	completeNoEntry bool
	// completeVoid completes a void pending sign-in.
	completeVoid bool
	// completeDropsOnError deletes the pending sign-in before the session
	// write, so that a failed write loses it.
	completeDropsOnError bool
	// pruneAll deletes each pending sign-in at a prune.
	pruneAll bool
	// anyScope accepts an entry of another scope.
	anyScope bool
	// racy runs a check and its write in two critical sections.
	racy bool
}

type pendingRow struct {
	p mfa.Pending
}

// fakeStore is an in-memory store of the ports of the suite.
type fakeStore struct {
	mfatest.Store

	codes    map[string]map[mfa.Digest]bool
	pending  map[mfa.Digest]*pendingRow
	sessions map[string]session.Session
	digests  map[session.Digest]string
	people   map[string]bool
	disabled map[string]bool
	log      []audit.Entry
	f        faults
	mu       sync.Mutex
}

func newFakeStore(f faults) *fakeStore {
	return &fakeStore{
		Store:    nil,
		codes:    map[string]map[mfa.Digest]bool{},
		pending:  map[mfa.Digest]*pendingRow{},
		sessions: map[string]session.Session{},
		digests:  map[session.Digest]string{},
		people:   map[string]bool{},
		disabled: map[string]bool{},
		log:      nil,
		f:        f,
		mu:       sync.Mutex{},
	}
}

// key returns the key of a record of a secret: the digest.
func (s *fakeStore) key(d mfa.Digest) mfa.Digest {
	return d
}

// checkEntry returns the error of an entry that the log refuses.
func (s *fakeStore) checkEntry(e audit.Entry) error {
	if s.f.anyScope {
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

func (s *fakeStore) CreatePrincipal(_ context.Context, p principal.Principal, _ audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.people[p.ID] = true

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

	if !s.f.replaceAnyCount {
		seen := map[mfa.Digest]bool{}
		for _, d := range ds {
			seen[d] = true
		}

		if len(ds) != mfa.RecoveryCodeCount || len(seen) != len(ds) {
			return mfa.ErrInvalid
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	set := map[mfa.Digest]bool{}
	if s.f.replaceKeepsOld {
		set = s.codes[personID]
		if set == nil {
			set = map[mfa.Digest]bool{}
		}
	}

	for _, d := range ds {
		set[s.key(d)] = true
	}

	s.codes[personID] = set
	s.log = append(s.log, e)

	return nil
}

func (s *fakeStore) UseRecoveryCode(_ context.Context, personID string, d mfa.Digest, e audit.Entry) (int, error) {
	if err := s.checkEntry(e); err != nil {
		return 0, err
	}

	if s.f.racy {
		s.mu.Lock()
		found := s.codes[personID][s.key(d)]
		s.mu.Unlock()

		time.Sleep(time.Millisecond)

		if !found {
			return 0, mfa.ErrNotFound
		}

		// The write runs with no second check: two calls pass the first.
		s.mu.Lock()
		defer s.mu.Unlock()

		delete(s.codes[personID], s.key(d))
		s.log = append(s.log, e)

		return len(s.codes[personID]), nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	owner := personID

	if s.f.useAnyPerson {
		for p, set := range s.codes {
			if set[s.key(d)] {
				owner = p
			}
		}
	}

	if !s.codes[owner][s.key(d)] {
		return 0, mfa.ErrNotFound
	}

	if !s.f.useKeepsCode {
		delete(s.codes[owner], s.key(d))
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

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.pending[s.key(d)] != nil {
		return mfa.ErrAlreadyExists
	}

	s.pending[s.key(d)] = &pendingRow{p: p}

	return nil
}

// live returns the pending sign-in d, with the errors of PendingByDigest.
// The caller holds the lock.
func (s *fakeStore) live(d mfa.Digest, at time.Time) (*pendingRow, error) {
	row := s.pending[s.key(d)]
	if row == nil || (!s.f.pendingNeverExpires && !at.Before(row.p.ExpiresAt)) {
		return nil, mfa.ErrNotFound
	}

	if row.p.Failures >= mfa.PendingMaxFailures {
		return row, mfa.ErrVoid
	}

	return row, nil
}

func (s *fakeStore) PendingByDigest(_ context.Context, d mfa.Digest, at time.Time) (mfa.Pending, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	row, err := s.live(d, at)
	if err != nil {
		return mfa.Pending{}, err
	}

	return row.p, nil
}

func (s *fakeStore) FailPending(_ context.Context, d mfa.Digest, at time.Time) (int, error) {
	if s.f.racy {
		s.mu.Lock()
		_, err := s.live(d, at)
		s.mu.Unlock()

		time.Sleep(time.Millisecond)

		if err != nil {
			return 0, err
		}

		// The write runs with no second check: many calls pass the first.
		s.mu.Lock()
		defer s.mu.Unlock()

		s.pending[s.key(d)].p.Failures++

		return s.pending[s.key(d)].p.Failures, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	row, err := s.live(d, at)
	if err != nil {
		if row != nil && s.f.failVoidCounts {
			row.p.Failures++
		}

		return 0, err
	}

	row.p.Failures++

	if s.f.failNeverVoid && row.p.Failures >= mfa.PendingMaxFailures {
		row.p.Failures = mfa.PendingMaxFailures - 1
	}

	return row.p.Failures, nil
}

func (s *fakeStore) CompletePending(
	_ context.Context,
	d mfa.Digest,
	at time.Time,
	ss session.Session,
	sd session.Digest,
	e audit.Entry,
) (mfa.Pending, error) {
	if err := s.checkEntry(e); err != nil {
		return mfa.Pending{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	row, err := s.live(d, at)
	if err != nil && !(errors.Is(err, mfa.ErrVoid) && s.f.completeVoid) {
		return mfa.Pending{}, err
	}

	if s.f.completeDropsOnError {
		delete(s.pending, s.key(d))
	}

	if err := s.checkSession(row.p, ss, sd); err != nil {
		return mfa.Pending{}, err
	}

	s.sessions[ss.ID] = ss
	s.digests[sd] = ss.ID

	if !s.f.completeKeepsPending {
		delete(s.pending, s.key(d))
	}

	if !s.f.completeNoEntry {
		s.log = append(s.log, e)
	}

	return row.p, nil
}

// checkSession returns the error of a session that CreateSession refuses.
func (s *fakeStore) checkSession(p mfa.Pending, ss session.Session, sd session.Digest) error {
	if ss.PrincipalID != p.PersonID && !s.f.completeOtherPerson {
		return mfa.ErrInvalid
	}

	if err := ss.Validate(); err != nil {
		return err
	}

	if _, taken := s.sessions[ss.ID]; taken {
		return session.ErrAlreadyExists
	}

	if _, taken := s.digests[sd]; taken {
		return session.ErrAlreadyExists
	}

	if s.disabled[ss.PrincipalID] {
		return session.ErrPrincipalDisabled
	}

	return nil
}

func (s *fakeStore) PrunePending(_ context.Context, at time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var n int64

	for d, row := range s.pending {
		if s.f.pruneAll || !at.Before(row.p.ExpiresAt) {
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

	return session.Match{Session: s.sessions[id]}, nil
}
