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
	"opendustpan.org/opendustpan/pkg/session"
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
		"with ErrInvalid, stores nothing and appends one denial entry"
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
	sessions   map[string]session.Session
	// knob names one deliberate fault of the fake, for a sensitivity test. It
	// is empty for a store that keeps every rule.
	knob    string
	entries []audit.Entry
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
		sessions:    make(map[string]session.Session),
		knob:        "",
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
func (s *fakeStore) AddPasskey(_ context.Context, _ mfa.Passkey, _ uint64, _ audit.Entry) (uint64, error) {
	return 0, errNotUsed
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

func (s *fakeStore) RemovePasskey(_ context.Context, _, _ string, _ uint64, _ audit.Entry) (uint64, error) {
	return 0, mfa.ErrNotFound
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
	_ context.Context, personID string, ds []mfa.Digest, e, refusal audit.Entry,
) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.scopeRefusal(e); err != nil {
		return err
	}

	if err := s.scopeRefusal(refusal); err != nil {
		return err
	}

	if err := s.requirePerson(personID); err != nil {
		return s.refuse(refusal, err)
	}

	if s.knob != "no-count" && (len(ds) != mfa.RecoveryCodeCount || !distinctDigests(ds)) {
		return s.refuse(refusal, mfa.ErrInvalid)
	}

	if s.knob == "no-delete" {
		s.recovery[personID] = append(s.recovery[personID], ds...)
	} else {
		s.recovery[personID] = slices.Clone(ds)
	}

	s.appendEntry(e)

	return nil
}

func (s *fakeStore) UseRecoveryCode(
	_ context.Context, personID string, d mfa.Digest, e, refusal audit.Entry,
) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.scopeRefusal(e); err != nil {
		return 0, err
	}

	if err := s.scopeRefusal(refusal); err != nil {
		return 0, err
	}

	if err := s.requirePerson(personID); err != nil {
		return 0, s.refuse(refusal, err)
	}

	owner := personID
	if s.knob == "any-person" {
		for id, codes := range s.recovery {
			if slices.Contains(codes, d) {
				owner = id
			}
		}
	}

	codes := s.recovery[owner]

	idx := slices.Index(codes, d)
	if s.knob == "rehash" {
		idx = slices.Index(codes, mfa.DigestOf(d[:]))
	}

	if idx < 0 {
		return 0, s.refuse(refusal, mfa.ErrNotFound)
	}

	if s.knob == "split-use" {
		s.mu.Unlock()
		pause()
		s.mu.Lock()
	}

	next := make([]mfa.Digest, 0, len(codes))
	next = append(next, codes...)

	if s.knob != "reuse" {
		next = slices.DeleteFunc(next, func(x mfa.Digest) bool { return x == d })
	}

	s.recovery[owner] = next
	s.appendEntry(e)

	return len(next), nil
}

func (s *fakeStore) RecoveryCodesLeft(_ context.Context, personID string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.recovery[personID]), nil
}

func (s *fakeStore) CreatePending(_ context.Context, p mfa.Pending, d mfa.Digest, denial audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Pending.Validate stores no entry.
	if s.knob != "no-validate" {
		if err := p.Validate(); err != nil {
			return err
		}
	}

	if err := s.scopeRefusal(denial); err != nil {
		return err
	}

	if err := s.requirePerson(p.PersonID); err != nil {
		return s.refuse(denial, err)
	}

	d = s.key(d)

	if _, ok := s.pending[d]; ok && s.knob != "overwrite" {
		return s.refuse(denial, mfa.ErrAlreadyExists)
	}

	s.pending[d] = p

	return nil
}

func (s *fakeStore) PendingByDigest(_ context.Context, d mfa.Digest, now time.Time) (mfa.Pending, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.live(d, now)
}

func (s *fakeStore) FailPending(_ context.Context, d mfa.Digest, now time.Time, denial audit.Entry) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := denial.Validate(); err != nil {
		return 0, fmt.Errorf("check the denial entry: %w", err)
	}

	p, err := s.live(d, now)
	if err != nil {
		if s.knob == "void-counts" && errors.Is(err, mfa.ErrVoid) {
			p = s.pending[d]
			p.Failures++
			s.pending[d] = p

			return p.Failures, nil
		}

		return 0, s.refuse(denial, err)
	}

	if s.knob == "split-fail" {
		s.mu.Unlock()
		pause()
		s.mu.Lock()
	}

	p.Failures++

	if s.knob == "no-count-fail" {
		p.Failures = 0
	}

	s.pending[d] = p

	if s.knob != "no-denial" {
		s.appendEntry(denial)
	}

	return p.Failures, nil
}

func (s *fakeStore) CompletePending(
	_ context.Context, d mfa.Digest, now time.Time, c *mfa.Completion, denial audit.Entry,
) (mfa.Pending, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.completionRefusal(c, denial); err != nil {
		return mfa.Pending{}, err
	}

	p, err := s.live(d, now)
	if err != nil {
		return mfa.Pending{}, s.refuse(denial, err)
	}

	if err := s.requirePerson(p.PersonID); err != nil {
		return mfa.Pending{}, s.refuse(denial, err)
	}

	sess := c.Session()

	if err := s.checkCompletion(p, sess); err != nil {
		return mfa.Pending{}, s.refuse(denial, err)
	}

	if s.knob == "split-complete" {
		s.mu.Unlock()
		pause()
		s.mu.Lock()
	}

	if s.knob == "drop-early" {
		delete(s.pending, d)
	}

	if _, ok := s.sessions[sess.ID]; ok {
		return mfa.Pending{}, s.refuse(denial, session.ErrAlreadyExists)
	}

	if s.knob != "keep-pending" {
		delete(s.pending, d)
	}

	s.sessions[sess.ID] = sess
	s.appendEntry(c.Entry())

	return p, nil
}

func (s *fakeStore) PrunePending(_ context.Context, now time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var n int64

	for d := range s.pending {
		if s.pending[d].ExpiresAt.After(now) && s.knob != "prune-all" {
			continue
		}

		delete(s.pending, d)

		n++
	}

	return n, nil
}

func (s *fakeStore) GetSession(_ context.Context, id string) (session.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sess, ok := s.sessions[id]
	if !ok {
		return session.Session{}, session.ErrNotFound
	}

	return sess, nil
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

// completionRefusal checks the entries of a complete before any write, and
// refuses a nil or a zero completion with the denial entry. The caller holds
// the lock.
func (s *fakeStore) completionRefusal(c *mfa.Completion, denial audit.Entry) error {
	// A completion with no action has no entry to check: its refusal below
	// stores denial. The fault acceptZero checks the entry of a zero
	// completion too, so that it fails with the entry error and not with
	// ErrInvalid.
	if c != nil && (c.Entry().Action != "" || s.acceptZero) {
		if err := s.scopeRefusal(c.Entry()); err != nil {
			return err
		}
	}

	if err := s.scopeRefusal(denial); err != nil {
		return err
	}

	if c == nil {
		return s.refuse(denial, fmt.Errorf("%w: the completion is nil", mfa.ErrInvalid))
	}

	// Defense in depth: mfa.NewCompletion refuses a zero session ID, so a
	// value it builds never fails this check. A zero value of the type
	// (new(mfa.Completion)) skips NewCompletion, and the store must refuse
	// it without the help of the constructor.
	if !s.acceptZero && c.Session().ID == "" {
		return s.refuse(denial, fmt.Errorf("%w: the completion has no session", mfa.ErrInvalid))
	}

	return nil
}

// refuse appends the denial entry e and returns err. The caller holds the
// lock. The knob "no-denial" removes the entry.
func (s *fakeStore) refuse(e audit.Entry, err error) error {
	if s.knob != "no-denial" {
		s.appendEntry(e)
	}

	return err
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

// teethEnv selects, in the child process, the fault that the fake has.
const teethEnv = "OPENDUSTPAN_MFASTORE_KNOB"

// teeth lists, for each case of the suite, a fault of the store that the
// case must catch. A case that passes on its faulty store has no teeth.
func teeth() []struct{ knob, name string } {
	return []struct{ knob, name string }{
		{"no-delete", "a replace stores the digests and deletes the earlier set"},
		{"no-count", "a replace with a count other than RecoveryCodeCount fails with ErrInvalid"},
		{"reuse", "a code works once and the count of codes left goes down"},
		{"rehash", "a code works once and the count of codes left goes down"},
		{"any-person", "a code of another person fails with ErrNotFound"},
		{"split-use", "two uses of one code at the same time: one wins"},
		{"overwrite", "a created pending sign-in reads back by its digest"},
		{"no-validate", "a created pending sign-in reads back by its digest"},
		{"no-expiry", "a pending sign-in after its expiry fails with ErrNotFound"},
		{"no-count-fail", "each failure counts and the failure at the limit makes it void"},
		{"no-void", "each failure counts and the failure at the limit makes it void"},
		{"void-counts", "a pending sign-in that is void fails with ErrVoid and counts nothing"},
		{"split-fail", "concurrent failures never pass PendingMaxFailures"},
		{
			"keep-pending",
			"a complete makes the session, deletes the pending sign-in and appends one entry in one transaction",
		},
		{"keep-pending", "a second complete fails with ErrNotFound and makes no session"},
		{"drop-early", "a complete whose session write fails keeps the pending sign-in"},
		{"other-person", "a complete for a session of another person fails with ErrInvalid"},
		{
			"no-session-check",
			"a session from CompletePending reads back through session.Store and meets each check of CreateSession",
		},
		{
			"no-disabled-check",
			"a session from CompletePending reads back through session.Store and meets each check of CreateSession",
		},
		{"no-void", "a complete of a void pending sign-in fails with ErrVoid"},
		{"split-complete", "two completes at the same time: one wins and one session exists"},
		{"prune-all", "a prune deletes the expired pending sign-ins only"},
		{"no-scope", "a change with an entry of another scope fails with audit.ErrInvalidEntry and changes nothing"},
		{"pending-truncate", "the store keeps the digest of a code and a pending secret, never the secret"},
		{
			"no-denial",
			"a fail of a pending sign-in appends one denial entry, counted or refused",
		},
		{"no-denial", "a replace with a count other than RecoveryCodeCount fails with ErrInvalid"},
		{"no-denial", "a code works once and the count of codes left goes down"},
		{"no-denial", "a code of another person fails with ErrNotFound"},
		{"no-denial", "a second complete fails with ErrNotFound and makes no session"},
		{"no-denial", "a complete whose session write fails keeps the pending sign-in"},
		{"no-denial", "a complete for a session of another person fails with ErrInvalid"},
		{"no-denial", "a complete of a void pending sign-in fails with ErrVoid"},
		{"no-denial", "a complete with a nil completion fails with ErrInvalid and keeps the pending sign-in"},
		{"no-denial", "a complete with a zero completion fails with ErrInvalid and keeps the pending sign-in"},
		{"no-denial", "a created pending sign-in reads back by its digest"},
		{
			"no-denial",
			"a created pending sign-in of a principal that is not a person or does not exist fails " +
				"with ErrInvalid, stores nothing and appends one denial entry",
		},
	}
}

// TestCasesHaveTeeth proves that each case fails on a store with a fault
// that it must catch. The child process runs the case against the faulty
// fake, and the case must fail there.
func TestCasesHaveTeeth(t *testing.T) {
	t.Parallel()

	if knob := os.Getenv(teethEnv); knob != "" {
		name := os.Getenv(teethEnv + "_CASE")

		mfatest.CheckCase(t, name, func(t *testing.T) mfatest.Store {
			t.Helper()

			s := newFakeStore(true)
			s.knob = knob

			return s
		})

		return
	}

	for _, tc := range teeth() {
		t.Run(tc.knob+"/"+tc.name, func(t *testing.T) {
			t.Parallel()

			out, err := testchild.Run(t, "^TestCasesHaveTeeth$", teethEnv+"="+tc.knob, teethEnv+"_CASE="+tc.name)
			if err == nil {
				t.Fatalf("the case passed on a store with the fault %q, want a failure", tc.knob)
			}

			if !strings.Contains(out, "--- FAIL: TestCasesHaveTeeth/") {
				t.Fatalf("the child output does not show the case failing:\n%s", out)
			}
		})
	}
}

// pause gives other goroutines time to run between the two halves of a split
// transaction.
func pause() {
	timer := time.NewTimer(20 * time.Millisecond)
	defer timer.Stop()

	<-timer.C
}

// scopeRefusal answers the refusal of an entry that is not in the scope
// @server, the scope of every entry of these ports. The knob "no-scope"
// removes it.
func (s *fakeStore) scopeRefusal(e audit.Entry) error {
	if s.knob == "no-scope" {
		return nil
	}

	if err := e.Validate(); err != nil {
		return fmt.Errorf("check entry: %w", err)
	}

	if e.Namespace != audit.ServerScope {
		return fmt.Errorf("%w: the entry names %q, not %q", audit.ErrInvalidEntry, e.Namespace, audit.ServerScope)
	}

	return nil
}

// key returns the key of the pending sign-in d. With the fault
// "pending-truncate" the store keeps only the first bytes of the digest.
func (s *fakeStore) key(d mfa.Digest) mfa.Digest {
	if s.knob == "pending-truncate" {
		clear(d[8:])
	}

	return d
}

// live returns the pending sign-in d, and the errors of PendingByDigest. The
// caller holds the lock.
func (s *fakeStore) live(d mfa.Digest, now time.Time) (mfa.Pending, error) {
	d = s.key(d)
	p, ok := s.pending[d]
	if !ok {
		return mfa.Pending{}, mfa.ErrNotFound
	}

	if !p.ExpiresAt.After(now) && s.knob != "no-expiry" {
		return mfa.Pending{}, mfa.ErrNotFound
	}

	if p.Failures >= mfa.PendingMaxFailures && s.knob != "no-void" {
		return mfa.Pending{}, mfa.ErrVoid
	}

	return p, nil
}

// checkSession makes the checks of session.Store.CreateSession that do not
// need a stored session. The caller holds the lock.
func (s *fakeStore) checkSession(sess session.Session) error {
	if s.knob != "no-session-check" {
		if err := sess.Validate(); err != nil {
			return fmt.Errorf("check session: %w", err)
		}
	}

	owner, ok := s.principals[sess.PrincipalID]
	if !ok || owner.Kind != principal.KindPerson {
		return session.ErrPrincipalNotFound
	}

	if !owner.DisabledAt.IsZero() && s.knob != "no-disabled-check" {
		return session.ErrPrincipalDisabled
	}

	return nil
}

// checkCompletion makes the checks of a session that completes the pending
// sign-in p. The caller holds the lock.
func (s *fakeStore) checkCompletion(p mfa.Pending, sess session.Session) error {
	if sess.PrincipalID != p.PersonID && s.knob != "other-person" {
		return fmt.Errorf("%w: the session names another person", mfa.ErrInvalid)
	}

	return s.checkSession(sess)
}
