package stepuptest_test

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

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/stepup/stepuptest"
	"opendustpan.org/opendustpan/internal/testchild"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

const (
	totpFake = "OPENDUSTPAN_TOTPSTORE_FAKE"
	noKind   = "no-kind"
)

const enrollNotPersonCase = "EnrollTOTP: a principal that is not a person or does not exist fails with ErrInvalid, stores nothing and appends one denial entry"

var errNotUsed = errors.New("not used")

func TestEnrollNotPersonDetectsNoKindCheck(t *testing.T) {
	t.Parallel()
	runTOTPSensitivity(t, enrollNotPersonCase)
}

func runTOTPSensitivity(t *testing.T, name string) {
	t.Helper()
	if os.Getenv(totpFake) == noKind {
		stepuptest.CheckTOTPCase(t, name, func(t *testing.T) stepuptest.TOTPStore {
			t.Helper()
			return newFakeTOTPStore(false)
		})
		return
	}
	stepuptest.CheckTOTPCase(t, name, func(t *testing.T) stepuptest.TOTPStore {
		t.Helper()
		return newFakeTOTPStore(true)
	})
	out, err := testchild.Run(t, "^"+t.Name()+"$", totpFake+"="+noKind)
	if err == nil {
		t.Fatalf("the case passed against the %s store, want a failure", noKind)
	}
	if !strings.Contains(out, "--- FAIL: "+t.Name()+"/") {
		t.Fatalf("the child output does not show the case failing:\n%s", out)
	}
}

type fakeTOTPStore struct {
	checkPerson bool
	mu          sync.Mutex
	principals  map[string]principal.Principal
	factors     map[string]stepup.TOTP
	entries     []audit.Entry
}

func newFakeTOTPStore(checkPerson bool) *fakeTOTPStore {
	s := new(fakeTOTPStore)
	s.checkPerson = checkPerson
	s.principals = make(map[string]principal.Principal)
	s.factors = make(map[string]stepup.TOTP)
	return s
}

func (s *fakeTOTPStore) EnrollTOTP(_ context.Context, f stepup.TOTP, e audit.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.requirePerson(f.PersonID); err != nil {
		s.appendEntry(e)
		return err
	}
	s.factors[f.PersonID] = f
	return nil
}

func (s *fakeTOTPStore) ConfirmTOTP(context.Context, string, string, time.Time, audit.Entry) error {
	return errNotUsed
}

func (s *fakeTOTPStore) TOTP(_ context.Context, personID string) (stepup.TOTP, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.factors[personID]
	if !ok {
		return stepup.TOTP{}, stepup.ErrNotFound
	}
	return f, nil
}

func (s *fakeTOTPStore) BeginTOTPAttempt(
	context.Context,
	string,
	time.Time,
	audit.Entry,
	audit.Entry,
) (stepup.Attempt, error) {
	return stepup.Attempt{}, errNotUsed
}

func (s *fakeTOTPStore) AcceptStep(context.Context, stepup.Attempt, int64, time.Time, audit.Entry) error {
	return errNotUsed
}

func (s *fakeTOTPStore) AcceptSignInStep(context.Context, string, string, int64, time.Time, audit.Entry) error {
	return errNotUsed
}

func (s *fakeTOTPStore) FailSignInStep(context.Context, string, string, time.Time, audit.Entry, audit.Entry) error {
	return errNotUsed
}
func (s *fakeTOTPStore) ResetTOTP(context.Context, string, audit.Entry) error { return errNotUsed }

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

func (s *fakeTOTPStore) requirePerson(id string) error {
	if !s.checkPerson {
		return nil
	}
	p, ok := s.principals[id]
	if !ok {
		return fmt.Errorf("%w: %w: %s", stepup.ErrInvalid, principal.ErrNotFound, id)
	}
	if p.Kind != principal.KindPerson {
		return fmt.Errorf(
			"%w: %w: the principal is a %s, not a person",
			stepup.ErrInvalid,
			principal.ErrNotFound,
			p.Kind,
		)
	}
	return nil
}

func (s *fakeTOTPStore) appendEntry(e audit.Entry) {
	e.Sequence = int64(len(s.entries) + 1)
	s.entries = append(s.entries, e)
}
