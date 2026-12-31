package principal_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

var (
	errTrustFresh = errors.New("principal test: fresh step refused")
	errTrustReach = errors.New("principal test: reach refused")
)

// trustReach is a principal.GroupReach whose check of a trust change returns
// err.
type trustReach struct {
	fakeReach

	err error
}

func (r trustReach) GroupTrustCheck(context.Context, identity.Principal, string) principal.MemberCheck {
	return func(context.Context, principal.GroupReads) error { return r.err }
}

func (r trustReach) GroupTrustEndCheck(context.Context, identity.Principal, string) principal.MemberCheck {
	return func(context.Context, principal.GroupReads) error { return r.err }
}

func (r trustReach) GroupOpenCheck(context.Context, identity.Principal, string) principal.MemberCheck {
	return func(context.Context, principal.GroupReads) error { return r.err }
}

// trustFresh returns a guard that asks for a step when required is true and
// refuses each step.
func trustFresh(t *testing.T, required bool) freshstep.Guard {
	t.Helper()

	g, err := freshstep.NewGuard(freshstep.PolicyFunc(func(context.Context) bool { return required }),
		func(context.Context, string) error { return errTrustFresh })
	if err != nil {
		t.Fatalf("fresh step guard: %v", err)
	}

	return g
}

func TestNewGroupTrust(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)

	if _, err := principal.NewGroupTrust("", at); !errors.Is(err, principal.ErrInvalid) {
		t.Fatalf("no setter: err = %v, want ErrInvalid", err)
	}

	for _, by := range []string{"ann\r\nroot", "ann\n", "ann\x00", "ann\u202e"} {
		if got, err := principal.NewGroupTrust(by, at); !errors.Is(err, principal.ErrInvalid) || got.Trusted() {
			t.Fatalf("setter %q = %+v, %v, want ErrInvalid", by, got, err)
		}
	}

	if _, err := principal.NewGroupTrust("ann", time.Time{}); !errors.Is(err, principal.ErrInvalid) {
		t.Fatalf("no time: err = %v, want ErrInvalid", err)
	}

	got, err := principal.NewGroupTrust("ann", at)
	if err != nil || !got.Trusted() || got.SetBy() != "ann" || !got.SetAt().Equal(at) {
		t.Fatalf("trust = %+v, %v, want ann at %v", got, err, at)
	}

	if (principal.GroupTrust{}).Trusted() {
		t.Fatal("the zero value is trusted")
	}
}

// TestGroupTrustGuards tests each guard of the service alone: a missing port,
// the fresh step and the check of the reach. Each refusal changes nothing, in
// the set and in the clear.
func TestGroupTrustGuards(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		with func(t *testing.T, s *principal.Service) *principal.Service
		want error
	}{
		{
			name: "no trust ports",
			want: principal.ErrNoGroupTrust,
			with: func(t *testing.T, s *principal.Service) *principal.Service {
				t.Helper()

				return s
			},
		},
		{
			name: "no reach port",
			want: principal.ErrNoGroupTrust,
			with: func(t *testing.T, s *principal.Service) *principal.Service {
				t.Helper()

				return s.WithGroupTrust(nil, trustFresh(t, false))
			},
		},
		{
			name: "a zero fresh guard",
			want: principal.ErrNoGroupTrust,
			with: func(t *testing.T, s *principal.Service) *principal.Service {
				t.Helper()

				return s.WithGroupTrust(trustReach{fakeReach: fakeReach{}, err: nil}, freshstep.Guard{})
			},
		},
		{name: "a stale step", want: errTrustFresh, with: func(t *testing.T, s *principal.Service) *principal.Service {
			t.Helper()

			return s.WithGroupTrust(trustReach{fakeReach: fakeReach{}, err: nil}, trustFresh(t, true))
		}},
		{
			name: "an uncovered reach",
			want: errTrustReach,
			with: func(t *testing.T, s *principal.Service) *principal.Service {
				t.Helper()

				return s.WithGroupTrust(trustReach{fakeReach: fakeReach{}, err: errTrustReach}, trustFresh(t, false))
			},
		},
	}

	for i := range tests {
		tc := &tests[i]
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			base := newServiceOverStore(t)
			checkTrustGuard(t, base, tc.with(t, base), tc.want)
		})
	}
}

// checkTrustGuard proves that svc refuses the set and the clear with want, and
// that each one changes nothing. base reads the store of svc.
func checkTrustGuard(t *testing.T, base, svc *principal.Service, want error) {
	t.Helper()

	g, err := base.CreateGroup(t.Context(), testEntry(), principal.GroupInput{Name: "ops", Description: ""})
	if err != nil {
		t.Fatalf("create group: %v", err)
	}

	if err := svc.TrustGroup(t.Context(), testEntry(), adminCaller(), g.ID); !errors.Is(err, want) {
		t.Fatalf("trust: err = %v, want %v", err, want)
	}

	if isTrusted(t, base, g.ID) {
		t.Fatal("a refused change set the trust")
	}

	allowed := base.WithGroupTrust(trustReach{fakeReach: fakeReach{}, err: nil}, trustFresh(t, false))
	if err := allowed.TrustGroup(t.Context(), testEntry(), adminCaller(), g.ID); err != nil {
		t.Fatalf("trust with each guard passed: %v", err)
	}

	if err := svc.ClearGroupTrust(t.Context(), testEntry(), adminCaller(), g.ID); !errors.Is(err, want) {
		t.Fatalf("clear: err = %v, want %v", err, want)
	}

	if !isTrusted(t, base, g.ID) {
		t.Fatal("a refused change cleared the trust")
	}
}

// TestGroupTrustRefusesAJobFirst proves that a job gets its refusal before the
// service reads anything: the service has no trust port, and no group has the
// ID. Without the check, the answer is ErrNoGroupTrust.
func TestGroupTrustRefusesAJobFirst(t *testing.T) {
	t.Parallel()

	s := newServiceOverStore(t)
	fromEntry := testEntry()
	fromEntry.JobID = "job-a"
	job := adminCaller()
	job.JobID = "job-a"

	for name, tc := range map[string]struct {
		entry  audit.Entry
		caller identity.Principal
	}{
		"the entry names a job":  {fromEntry, adminCaller()},
		"the caller names a job": {testEntry(), job},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			err := s.TrustGroup(t.Context(), tc.entry, tc.caller, "grp-none")
			if !errors.Is(err, identity.ErrJobTokenPhase) {
				t.Errorf("trust: err = %v, want ErrJobTokenPhase", err)
			}

			err = s.ClearGroupTrust(t.Context(), tc.entry, tc.caller, "grp-none")
			if !errors.Is(err, identity.ErrJobTokenPhase) {
				t.Errorf("clear: err = %v, want ErrJobTokenPhase", err)
			}
		})
	}
}

func isTrusted(t *testing.T, s *principal.Service, id string) bool {
	t.Helper()

	got, err := s.GroupTrusts(t.Context(), []string{id})
	if err != nil {
		t.Fatalf("read the trust: %v", err)
	}

	return got[id].Trusted()
}

// TestOpenAClosedGroupNeedsEachGuard proves that a change that opens a closed
// group stops at each guard alone, and that a rename and a close need none.
func TestOpenAClosedGroupNeedsEachGuard(t *testing.T) {
	t.Parallel()

	base := newServiceOverStore(t)
	e := testEntry()
	caller := adminCaller()

	g, err := base.CreateGroup(t.Context(), e, principal.GroupInput{Name: "ops", Description: ""})
	if err != nil {
		t.Fatalf("create group: %v", err)
	}

	closed, open, text := true, false, "Runs the platform"

	toClose := principal.GroupUpdate{Name: nil, Description: nil, ClosedToIdentityProvider: &closed}
	if _, err = base.UpdateGroup(t.Context(), e, caller, g.ID, toClose); err != nil {
		t.Fatalf("close the group: %v", err)
	}

	toOpen := principal.GroupUpdate{Name: nil, Description: nil, ClosedToIdentityProvider: &open}

	for _, tc := range []struct {
		svc  *principal.Service
		want error
		name string
	}{
		{name: "no ports", svc: base, want: principal.ErrNoGroupTrust},
		{name: "no reach", svc: base.WithGroupTrust(nil, trustFresh(t, false)), want: principal.ErrNoGroupTrust},
		{
			name: "no fresh step",
			svc:  base.WithGroupTrust(trustReach{fakeReach: fakeReach{}, err: nil}, freshstep.Guard{}), want: principal.ErrNoGroupTrust,
		},
		{name: "a stale step", svc: base.WithGroupTrust(trustReach{fakeReach: fakeReach{}, err: nil}, trustFresh(t, true)), want: errTrustFresh},
		{
			name: "an uncovered reach",
			svc:  base.WithGroupTrust(trustReach{fakeReach: fakeReach{}, err: errTrustReach}, trustFresh(t, false)), want: errTrustReach,
		},
	} {
		if _, err = tc.svc.UpdateGroup(t.Context(), e, caller, g.ID, toOpen); !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}

		if got, getErr := base.GetGroup(t.Context(), g.ID); getErr != nil || !got.ClosedToIdentityProvider {
			t.Errorf("%s: group = %+v, %v; want it closed", tc.name, got, getErr)
		}
	}

	describe := principal.GroupUpdate{Name: nil, Description: &text, ClosedToIdentityProvider: nil}
	if _, err = base.UpdateGroup(t.Context(), e, caller, g.ID, describe); err != nil {
		t.Fatalf("change the description: %v", err)
	}

	allowed := base.WithGroupTrust(trustReach{fakeReach: fakeReach{}, err: nil}, trustFresh(t, false))

	got, err := allowed.UpdateGroup(t.Context(), e, caller, g.ID, toOpen)
	if err != nil || got.ClosedToIdentityProvider {
		t.Fatalf("open the group: %+v, %v", got, err)
	}
}
