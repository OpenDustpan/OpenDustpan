// Sensitivity tests for the conformance suite: each test runs mfatest.Run
// in a child process against a fake store that has no person-only check,
// and checks the child fails on the matching case with a body. A fake that
// the suite cannot catch fails the test. The child re-executes the same
// test with mfaFake set, so the real case code does the checking. The
// parent runs the same case against the fake with the check, so the case
// must pass there too.
package mfatest_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/testchild"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/mfa/mfatest"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// mfaFake selects the fake store the child process serves to the suite.
const mfaFake = "OPENDUSTPAN_MFASTORE_FAKE"

// noKind is the value of mfaFake that serves a store without the person-only
// check.
const noKind = "no-kind"

// noZero is the value of mfaFake that serves a store without the refusal of a
// zero completion.
const noZero = "no-zero"

// The names of the two cases that have a body. They repeat the names of the
// case lists of the suite: CheckCase fails the test when they differ.
const (
	recoveryNotPersonCase = "a replace or a use for a principal that is not a person or does not exist fails with " +
		"ErrInvalid, stores nothing and appends one denial entry"
	completeZeroCase     = "a complete with a zero completion fails with ErrInvalid and keeps the pending sign-in"
	pendingNotPersonCase = "a created pending sign-in of a principal that is not a person or does not exist fails " +
		"with ErrInvalid and stores nothing"
)

// errNotUsed is the error of a fake method that no case of Run calls.
var errNotUsed = errors.New("not used")

// TestRecoveryNotPersonDetectsNoKindCheck proves that the recovery-code case
// of the person-only rule fails on a store without the check, and passes on
// the store with it.
func TestRecoveryNotPersonDetectsNoKindCheck(t *testing.T) {
	t.Parallel()

	runNotPersonSensitivity(t, recoveryNotPersonCase)
}

// TestPendingNotPersonDetectsNoKindCheck proves that the pending sign-in case
// of the person-only rule fails on a store without the check, and passes on
// the store with it.
func TestPendingNotPersonDetectsNoKindCheck(t *testing.T) {
	t.Parallel()

	runNotPersonSensitivity(t, pendingNotPersonCase)
}

// TestCompleteZeroDetectsNoZeroCheck proves that the zero completion case
// fails on a store without the refusal, and passes on the store with it.
func TestCompleteZeroDetectsNoZeroCheck(t *testing.T) {
	t.Parallel()

	if os.Getenv(mfaFake) == noZero {
		mfatest.CheckCase(t, completeZeroCase, func(t *testing.T) mfatest.Store {
			t.Helper()

			s := newFakeStore(true)
			s.acceptZero = true

			return s
		})

		return
	}

	mfatest.CheckCase(t, completeZeroCase, func(t *testing.T) mfatest.Store {
		t.Helper()

		return newFakeStore(true)
	})

	out, err := testchild.Run(t, "^"+t.Name()+"$", mfaFake+"="+noZero)
	wantChildFailure(t, out, err)
}

// runNotPersonSensitivity runs the case with the name against the fake
// without the person-only check in a child process and fails when the child
// passes, and runs the case against the fake with the check in this process,
// where it must pass.
func runNotPersonSensitivity(t *testing.T, name string) {
	t.Helper()

	if os.Getenv(mfaFake) == noKind {
		mfatest.CheckCase(t, name, func(t *testing.T) mfatest.Store {
			t.Helper()

			return newFakeStore(false)
		})

		return
	}

	mfatest.CheckCase(t, name, func(t *testing.T) mfatest.Store {
		t.Helper()

		return newFakeStore(true)
	})

	out, err := testchild.Run(t, "^"+t.Name()+"$", mfaFake+"="+noKind)
	wantChildFailure(t, out, err)
}

// wantChildFailure fails the test when the child process passed, or when its
// output does not show the subtest of the calling test failing.
func wantChildFailure(t *testing.T, out string, err error) {
	t.Helper()

	if err == nil {
		t.Fatalf("the case passed against the %s store, want a failure", noKind)
	}

	if !strings.Contains(out, "--- FAIL: "+t.Name()+"/") {
		t.Fatalf("the child output does not show the case failing:\n%s", out)
	}
}

// fakeStore is an in-memory store for the cases of Run. It keeps the
// principals, the recovery codes, the pending sign-ins and the audit
// entries. With checkPerson it has the person-only check of the real stores;
// without it the check is absent, so that a sensitivity test can prove that
// the case needs it.
type fakeStore struct {
	checkPerson bool
	// acceptZero removes the refusal of a zero completion, so that a
	// sensitivity test can prove that the case needs it.
	acceptZero bool
	mu         sync.Mutex
	principals map[string]principal.Principal
	recovery   map[string][]mfa.Digest
	pending    map[mfa.Digest]mfa.Pending
	entries    []audit.Entry
}

// newFakeStore returns an empty store for one subtest.
func newFakeStore(checkPerson bool) *fakeStore {
	return &fakeStore{
		checkPerson: checkPerson,
		acceptZero:  false,
		mu:          sync.Mutex{},
		principals:  make(map[string]principal.Principal),
		recovery:    make(map[string][]mfa.Digest),
		pending:     make(map[mfa.Digest]mfa.Pending),
		entries:     nil,
	}
}

// distinctDigests reports whether every digest of ds appears once.
func distinctDigests(ds []mfa.Digest) bool {
	seen := make(map[mfa.Digest]struct{}, len(ds))

	for _, d := range ds {
		if _, ok := seen[d]; ok {
			return false
		}

		seen[d] = struct{}{}
	}

	return true
}

// AddPasskey is not called by any case of Run: the fake refuses instead of
// guessing what the port would do.
func (s *fakeStore) AddPasskey(_ context.Context, _ mfa.Passkey, _ audit.Entry) error {
	return errNotUsed
}

// Passkeys answers an empty list: no case of Run stores a passkey.
func (s *fakeStore) Passkeys(_ context.Context, _ string) ([]mfa.Passkey, error) {
	return []mfa.Passkey{}, nil
}

func (s *fakeStore) PasskeyByCredentialID(_ context.Context, _ []byte) (mfa.Passkey, error) {
	return mfa.Passkey{}, mfa.ErrNotFound
}

func (s *fakeStore) RecordUse(_ context.Context, _ mfa.PasskeyUse, _ audit.Entry) error {
	return mfa.ErrNotFound
}

func (s *fakeStore) RemovePasskey(_ context.Context, _, _ string, _ audit.Entry) error {
	return mfa.ErrNotFound
}

func (s *fakeStore) RotatePasskey(_ context.Context, _, _ string, _ mfa.Passkey, _ audit.Entry) error {
	return mfa.ErrNotFound
}

// AddBreakGlassPerson is not called by any case of Run: the fake refuses
// instead of guessing what the port would do.
func (s *fakeStore) AddBreakGlassPerson(
	_ context.Context, _ principal.Principal, _ mfa.Passkey, _ audit.Entry,
) error {
	return errNotUsed
}

// CreateChallenge is not called by any case of Run: the fake refuses instead
// of guessing what the port would do.
func (s *fakeStore) CreateChallenge(_ context.Context, _ mfa.Challenge, _ mfa.Digest) error {
	return errNotUsed
}

func (s *fakeStore) TakeChallenge(_ context.Context, _ mfa.Digest, _ time.Time) (mfa.Challenge, error) {
	return mfa.Challenge{}, mfa.ErrNotFound
}

func (s *fakeStore) ReplaceRecoveryCodes(
	_ context.Context, personID string, ds []mfa.Digest, e audit.Entry,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.requirePerson(personID); err != nil {
		s.appendEntry(e)

		return err
	}

	if len(ds) != mfa.RecoveryCodeCount || !distinctDigests(ds) {
		return mfa.ErrInvalid
	}

	s.recovery[personID] = slices.Clone(ds)

	return nil
}

func (s *fakeStore) UseRecoveryCode(_ context.Context, personID string, d mfa.Digest, e audit.Entry) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.requirePerson(personID); err != nil {
		s.appendEntry(e)

		return 0, err
	}

	codes, ok := s.recovery[personID]
	if !ok {
		return 0, mfa.ErrNotFound
	}

	idx := slices.Index(codes, d)
	if idx < 0 {
		return len(codes), mfa.ErrNotFound
	}

	next := make([]mfa.Digest, 0, len(codes)-1)
	next = append(next, codes[:idx]...)
	next = append(next, codes[idx+1:]...)
	s.recovery[personID] = next
	s.appendEntry(e)

	return len(next), nil
}

func (s *fakeStore) RecoveryCodesLeft(_ context.Context, personID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.recovery[personID]), nil
}

func (s *fakeStore) CreatePending(_ context.Context, p mfa.Pending, d mfa.Digest) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.requirePerson(p.PersonID); err != nil {
		return err
	}

	if _, ok := s.pending[d]; ok {
		return mfa.ErrAlreadyExists
	}

	s.pending[d] = p

	return nil
}

func (s *fakeStore) PendingByDigest(_ context.Context, d mfa.Digest, now time.Time) (mfa.Pending, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p, ok := s.pending[d]
	if !ok {
		return mfa.Pending{}, mfa.ErrNotFound
	}

	if !p.ExpiresAt.After(now) {
		return mfa.Pending{}, mfa.ErrNotFound
	}

	if p.Failures >= mfa.PendingMaxFailures {
		return mfa.Pending{}, mfa.ErrVoid
	}

	return p, nil
}

func (s *fakeStore) FailPending(_ context.Context, _ mfa.Digest, _ time.Time) (int, error) {
	return 0, mfa.ErrNotFound
}

func (s *fakeStore) CompletePending(
	_ context.Context, _ mfa.Digest, _ time.Time, c *mfa.Completion,
) (mfa.Pending, error) {
	if c == nil {
		return mfa.Pending{}, fmt.Errorf("%w: the completion is nil", mfa.ErrInvalid)
	}

	// Defense in depth: mfa.NewCompletion refuses a zero session ID, so a
	// value it builds never fails this check. A zero value of the type
	// (new(mfa.Completion)) skips NewCompletion, and the store must refuse
	// it without the help of the constructor.
	if !s.acceptZero && c.Session().ID == "" {
		return mfa.Pending{}, fmt.Errorf("%w: the completion has no session", mfa.ErrInvalid)
	}

	return mfa.Pending{}, mfa.ErrNotFound
}

func (s *fakeStore) PrunePending(_ context.Context, _ time.Time) (int64, error) {
	return 0, nil
}

func (s *fakeStore) Append(_ context.Context, fence namespace.Fence, e audit.Entry) (audit.Entry, error) {
	if err := e.Validate(); err != nil {
		return audit.Entry{}, fmt.Errorf("append entry: %w", err)
	}

	if e.Namespace != fence.Namespace {
		return audit.Entry{}, fmt.Errorf(
			"%w: entry names %q, fence names %q", audit.ErrInvalidEntry, e.Namespace, fence.Namespace,
		)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.appendEntry(e), nil
}

func (s *fakeStore) List(_ context.Context, ns namespace.Name, page audit.Page) (audit.Listing, error) {
	p, err := page.Normalized()
	if err != nil {
		return audit.Listing{}, fmt.Errorf("list entries: %w", err)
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

func (s *fakeStore) Check(_ context.Context, ns namespace.Name) (audit.CheckResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var checked int64

	for i := range s.entries {
		if s.entries[i].Namespace == ns {
			checked++
		}
	}

	return audit.CheckResult{Checked: checked, BadSequence: 0, Unchained: checked, Valid: true}, nil
}

func (s *fakeStore) CreatePrincipal(_ context.Context, p principal.Principal, e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.principals[p.ID]; ok {
		return fmt.Errorf("create principal %q: %w", p.ID, principal.ErrAlreadyExists)
	}

	for id := range s.principals {
		if s.principals[id].Subject == p.Subject {
			return fmt.Errorf("create principal %q: %w", p.ID, principal.ErrAlreadyExists)
		}
	}

	s.principals[p.ID] = p
	s.appendEntry(e)

	return nil
}

func (s *fakeStore) GetPrincipal(_ context.Context, id string) (principal.Principal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p, ok := s.principals[id]
	if !ok {
		return principal.Principal{}, fmt.Errorf("get principal %q: %w", id, principal.ErrNotFound)
	}

	return p, nil
}

func (s *fakeStore) GetPrincipalBySubject(_ context.Context, subject string) (principal.Principal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for id := range s.principals {
		if s.principals[id].Subject == subject {
			return s.principals[id], nil
		}
	}

	return principal.Principal{}, fmt.Errorf("get the principal of the subject %q: %w", subject, principal.ErrNotFound)
}

func (s *fakeStore) ListPrincipals(
	_ context.Context, q principal.Query, kind principal.Kind, source principal.Source,
) ([]principal.Principal, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	matched := make([]principal.Principal, 0, len(s.principals))

	for id := range s.principals {
		if principalMatches(s.principals[id], q, kind, source) {
			matched = append(matched, s.principals[id])
		}
	}

	total := int64(len(matched))

	slices.SortFunc(matched, func(a, b principal.Principal) int {
		return strings.Compare(a.Subject, b.Subject)
	})

	matched = principalsAfter(matched, q.After)

	if q.Limit > 0 && len(matched) > q.Limit {
		matched = matched[:q.Limit]
	}

	return matched, total, nil
}

func (s *fakeStore) UpdatePrincipal(_ context.Context, next principal.Principal, e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, ok := s.principals[next.ID]
	if !ok {
		return fmt.Errorf("update principal %q: %w", next.ID, principal.ErrNotFound)
	}

	stored.DisplayName = next.DisplayName
	stored.UpdatedAt = e.At
	s.principals[next.ID] = stored
	s.appendEntry(e)

	return nil
}

func (s *fakeStore) DeletePrincipal(_ context.Context, id string, e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.principals[id]; !ok {
		return fmt.Errorf("delete principal %q: %w", id, principal.ErrNotFound)
	}

	delete(s.principals, id)
	s.appendEntry(e)

	return nil
}

func (s *fakeStore) EnablePrincipal(_ context.Context, id string, e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, ok := s.principals[id]
	if !ok {
		return fmt.Errorf("enable principal %q: %w", id, principal.ErrNotFound)
	}

	if stored.DisabledAt.IsZero() {
		return fmt.Errorf("enable principal %q: %w", id, principal.ErrNotDisabled)
	}

	stored.DisabledAt = time.Time{}
	stored.UpdatedAt = e.At
	s.principals[id] = stored
	s.appendEntry(e)

	return nil
}

func (s *fakeStore) DisablePrincipal(_ context.Context, id string, e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, ok := s.principals[id]
	if !ok {
		return fmt.Errorf("disable principal %q: %w", id, principal.ErrNotFound)
	}

	if !stored.DisabledAt.IsZero() {
		return fmt.Errorf("disable principal %q: %w", id, principal.ErrDisabled)
	}

	stored.DisabledAt = e.At
	stored.UpdatedAt = e.At
	s.principals[id] = stored
	s.appendEntry(e)

	return nil
}

// requirePerson answers nil when the principal with the ID id exists and is
// a person, and the refusal of the person-only rule otherwise: sentinel
// wrapped with principal.ErrNotFound, as the passkey store answers. The
// caller holds the lock. Without the check every ID passes.
func (s *fakeStore) requirePerson(id string) error {
	if !s.checkPerson {
		return nil
	}

	p, ok := s.principals[id]
	if !ok {
		return fmt.Errorf("%w: %w: %s", mfa.ErrInvalid, principal.ErrNotFound, id)
	}

	if p.Kind != principal.KindPerson {
		return fmt.Errorf("%w: %w: the principal is a %s, not a person", mfa.ErrInvalid, principal.ErrNotFound, p.Kind)
	}

	return nil
}

// appendEntry gives e its sequence and appends it. The caller holds the
// lock.
func (s *fakeStore) appendEntry(e audit.Entry) audit.Entry {
	e.Sequence = int64(len(s.entries) + 1)
	s.entries = append(s.entries, e)

	return e
}

// principalMatches reports whether p passes the kind, the source and the
// installation-only filters of q.
func principalMatches(p principal.Principal, q principal.Query, kind principal.Kind, source principal.Source) bool {
	if kind != "" && p.Kind != kind {
		return false
	}

	if source != "" && p.Source != source {
		return false
	}

	return !q.InstallationOnly || p.Namespace == ""
}

// principalsAfter returns the principals of ps, in order, whose subject is
// after the subject after. An empty after keeps all of them.
func principalsAfter(ps []principal.Principal, after string) []principal.Principal {
	if after == "" {
		return ps
	}

	kept := make([]principal.Principal, 0, len(ps))

	for i := range ps {
		if ps[i].Subject > after {
			kept = append(kept, ps[i])
		}
	}

	return kept
}
