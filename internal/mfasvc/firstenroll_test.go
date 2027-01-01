package mfasvc_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/webauthntest"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// firstPasskey is a passkey service that takes the enrollment codes of a TOTP
// fixture.
type firstPasskey struct{ *totpFixture }

func newFirstPasskey(t *testing.T) firstPasskey {
	t.Helper()

	f := newTOTPFixture(t, nil)

	first, err := mfasvc.NewFirstEnrollment(f.store, f.store, f.store, f.codes)
	if err != nil {
		t.Fatalf("first enrollment: %v", err)
	}

	f.fixture.svc.AllowFirstEnrollment(first)

	return firstPasskey{totpFixture: f}
}

// stale returns alice in a session with no fresh step.
func (f firstPasskey) stale(t *testing.T) mfasvc.Actor {
	t.Helper()

	a := f.actorNow(t, alice)
	a.Fresh = false

	return a
}

// response begins a ceremony of a and returns the response of a new
// authenticator.
func (f firstPasskey) response(t *testing.T, a mfasvc.Actor) []byte {
	t.Helper()

	options, err := f.fixture.svc.BeginRegistration(t.Context(), a, personOf(alice))
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	c, err := webauthntest.ChallengeOf(options)
	if err != nil {
		t.Fatalf("challenge: %v", err)
	}

	cred, err := webauthntest.NewCredential([]byte(alice), true)
	if err != nil {
		t.Fatalf("credential: %v", err)
	}

	response, err := f.auth.Register(cred, webauthntest.For(c))
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	return response
}

// finish ends a new ceremony of a with the enrollment code.
func (f firstPasskey) finish(t *testing.T, a mfasvc.Actor, code string) error {
	t.Helper()

	response := f.response(t, a)
	_, _, err := f.fixture.svc.FinishRegistration(t.Context(), a, personOf(alice),
		mfasvc.NewPasskey{Name: "laptop", EnrollmentCode: code, Response: response})

	return err
}

func (f firstPasskey) wantPasskeys(t *testing.T, want int) {
	t.Helper()

	keys, err := f.store.Passkeys(t.Context(), alice)
	if err != nil || len(keys) != want {
		t.Fatalf("passkeys = %d, %v; want %d", len(keys), err, want)
	}
}

// TestFirstPasskeyWithCode covers the first factor of a person: no code and a
// wrong code add nothing, a ceremony that fails keeps the code, and the right
// code adds one passkey. After it, a code never replaces the fresh step.
func TestFirstPasskeyWithCode(t *testing.T) {
	t.Parallel()

	f := newFirstPasskey(t)
	code := mustIssue(t, f.codes, f.admin).Text

	if err := f.finish(t, f.stale(t), ""); !errors.Is(err, mfa.ErrFreshStep) {
		t.Fatalf("no code: err = %v, want ErrFreshStep", err)
	}

	if refused := f.entries(t, mfasvc.ActionEnrollmentCodeRefused); len(refused) != 0 {
		t.Fatalf("refused codes = %d, want 0: no code is not a wrong code", len(refused))
	}

	finishErr := f.finish(
		t,
		f.stale(t),
		"ABCD-EFGH-IJKL-MNOP-QRST-UVWX-YA",
	)
	if !errors.Is(finishErr, mfasvc.ErrSecondFactorFailed) {
		t.Fatalf("wrong code: err = %v, want ErrSecondFactorFailed", finishErr)
	}

	_, _, err := f.fixture.svc.FinishRegistration(t.Context(), f.stale(t), personOf(alice),
		mfasvc.NewPasskey{Name: "laptop", EnrollmentCode: code, Response: []byte(`{}`)})
	if err == nil {
		t.Fatal("a response that is not valid added a passkey")
	}

	f.wantPasskeys(t, 0)

	if used := f.entries(t, mfasvc.ActionEnrollmentCodeUsed); len(used) != 0 {
		t.Fatalf("used entries = %d, want 0: a failed ceremony costs no code", len(used))
	}

	if err = f.finish(t, f.stale(t), code); err != nil {
		t.Fatalf("right code: %v", err)
	}

	f.wantPasskeys(t, 1)

	_, err = f.fixture.svc.BeginRegistration(t.Context(), f.stale(t), personOf(alice))
	if !errors.Is(err, mfa.ErrFreshStep) {
		t.Fatalf("begin of the second passkey with no fresh step: err = %v, want ErrFreshStep", err)
	}
}

// TestFirstPasskeyAfterAnotherFactor adds a factor between the begin and the
// finish. The enrollment code is then no proof, also a new and valid one.
func TestFirstPasskeyAfterAnotherFactor(t *testing.T) {
	t.Parallel()

	f := newFirstPasskey(t)
	a := f.stale(t)
	response := f.response(t, a)
	f.activeTOTP(t)

	code := mustIssue(t, f.codes, f.admin).Text
	a = f.stale(t)

	_, _, err := f.fixture.svc.FinishRegistration(t.Context(), a, personOf(alice),
		mfasvc.NewPasskey{Name: "laptop", EnrollmentCode: code, Response: response})
	if !errors.Is(err, mfa.ErrFreshStep) {
		t.Fatalf("finish: err = %v, want ErrFreshStep", err)
	}

	f.wantPasskeys(t, 0)

	if used := f.entries(t, mfasvc.ActionEnrollmentCodeUsed); len(used) != 1 {
		t.Fatalf("used entries = %d, want only the one of the TOTP factor", len(used))
	}
}

// TestFirstPasskeyFailsClosed proves that a factor read that fails begins no
// ceremony and writes one entry, and that a service with no codes needs the
// fresh step.
func TestFirstPasskeyFailsClosed(t *testing.T) {
	t.Parallel()

	f := newFirstPasskey(t)

	first, err := mfasvc.NewFirstEnrollment(downPasskeys{}, f.store, f.store, f.codes)
	if err != nil {
		t.Fatalf("first enrollment: %v", err)
	}

	for name, tc := range map[string]struct {
		first *mfasvc.FirstEnrollment
		want  error
	}{
		"factors down": {first: first, want: mfa.ErrUnavailable},
		"no codes":     {first: nil, want: mfa.ErrFreshStep},
	} {
		f.fixture.svc.AllowFirstEnrollment(tc.first)

		before := len(f.entries(t, mfasvc.ActionAddRefused))

		_, err = f.fixture.svc.BeginRegistration(t.Context(), f.stale(t), personOf(alice))
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", name, err, tc.want)
		}

		refused := f.entries(t, mfasvc.ActionAddRefused)
		if len(refused) != before+1 {
			t.Errorf("%s: refusal entries = %d, want %d", name, len(refused), before+1)
		}

		for i := range refused {
			if refused[i].Outcome == audit.OutcomeSuccess {
				t.Errorf("%s: a refusal has the outcome success", name)
			}
		}
	}
}

// TestNewFirstEnrollmentNeedsEachPort proves that no part is optional.
func TestNewFirstEnrollmentNeedsEachPort(t *testing.T) {
	t.Parallel()

	f := newTOTPFixture(t, nil)

	for name, build := range map[string]func() error{
		"passkeys": func() error { _, err := mfasvc.NewFirstEnrollment(nil, f.store, f.store, f.codes); return err },
		"TOTP":     func() error { _, err := mfasvc.NewFirstEnrollment(f.store, nil, f.store, f.codes); return err },
		"persons":  func() error { _, err := mfasvc.NewFirstEnrollment(f.store, f.store, nil, f.codes); return err },
		"codes":    func() error { _, err := mfasvc.NewFirstEnrollment(f.store, f.store, f.store, nil); return err },
	} {
		if err := build(); !errors.Is(err, mfasvc.ErrMissingDependency) {
			t.Errorf("no %s: err = %v, want ErrMissingDependency", name, err)
		}
	}
}

// TestFirstPasskeyOfBreakGlassIsRefused proves the check of the service alone:
// the account holds no factor here, so no other check refuses it. A person that
// cannot be read is refused too.
func TestFirstPasskeyOfBreakGlassIsRefused(t *testing.T) {
	t.Parallel()

	var glass principal.Principal
	glass.ID, glass.Kind, glass.BreakGlass = alice, principal.KindPerson, true

	demo := glass
	demo.BreakGlass, demo.Subject = false, principal.DemoSubject

	down := fixedPerson{err: errStoreDown, person: glass}

	for name, tc := range map[string]struct {
		want    error
		persons fixedPerson
		fresh   bool
	}{
		"break-glass account": {
			persons: fixedPerson{err: nil, person: glass}, fresh: false, want: mfasvc.ErrBreakGlassFactor,
		},
		"demo person": {persons: fixedPerson{err: nil, person: demo}, fresh: false, want: localuser.ErrDemoFixed},
		"demo person with a fresh step": {
			persons: fixedPerson{err: nil, person: demo}, fresh: true, want: localuser.ErrDemoFixed,
		},
		"the persons are down":                   {persons: down, fresh: false, want: mfa.ErrUnavailable},
		"the persons are down with a fresh step": {persons: down, fresh: true, want: mfa.ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFirstPasskey(t)

			first, err := mfasvc.NewFirstEnrollment(f.store, f.store, tc.persons, f.codes)
			if err != nil {
				t.Fatalf("first enrollment: %v", err)
			}

			f.fixture.svc.AllowFirstEnrollment(first)

			a := f.stale(t)
			a.Fresh = tc.fresh

			if _, err = f.fixture.svc.BeginRegistration(t.Context(), a, personOf(alice)); !errors.Is(err, tc.want) {
				t.Fatalf("begin: err = %v, want %v", err, tc.want)
			}

			if refused := f.entries(t, mfasvc.ActionAddRefused); len(refused) != 1 {
				t.Fatalf("refusal entries = %d, want 1", len(refused))
			}
		})
	}
}
