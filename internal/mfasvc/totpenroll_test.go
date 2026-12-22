package mfasvc_test

import (
	"context"
	"encoding/base32"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/mfasvc"
	"opendustpan.org/opendustpan/internal/sessionkeysvc/sessionkeytest"
	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/internal/totp"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// totpFixture is the enrollment of a TOTP factor over the store of a fixture.
type totpFixture struct {
	*fixture

	svc   *mfasvc.TOTPEnrollment
	codes *mfasvc.EnrollmentCodes
	admin *mfasvc.Actor
}

var errStoreDown = errors.New("the store is down")

func newTOTPFixture(t *testing.T, change func(cfg *mfasvc.TOTPEnrollmentConfig)) *totpFixture {
	t.Helper()

	f := newFixture(t)

	secrets, err := secret.NewInstallationSecrets(secret.InstallationConfig{
		Keys: f.store, Wrapper: sessionkeytest.NewRingHarness(t).Wrapper, Now: f.clock.now,
	})
	if err != nil {
		t.Fatalf("secrets: %v", err)
	}

	sealer, err := totp.New(secrets)
	if err != nil {
		t.Fatalf("codes: %v", err)
	}

	codes := enrollmentCodesOf(t, f, nil)
	cfg := mfasvc.TOTPEnrollmentConfig{
		TOTP: f.store, Passkeys: f.store, Codes: sealer, Enrollment: codes, Audit: f.store, Locks: f.store,
		Now: f.clock.now, Log: nil,
	}

	if change != nil {
		change(&cfg)
	}

	svc, err := mfasvc.NewTOTPEnrollment(cfg)
	if err != nil {
		t.Fatalf("service: %v", err)
	}

	return &totpFixture{fixture: f, svc: svc, codes: codes, admin: issuerOf(t, f, access.RoleSiteAdministrator)}
}

// code returns the code of the app of the person for the factor n now.
func (f *totpFixture) code(t *testing.T, n mfasvc.NewTOTP) string {
	t.Helper()

	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(n.Secret)
	if err != nil {
		t.Fatalf("the secret is not base32: %v", err)
	}

	return totp.Code(raw, totp.StepOf(f.clock.now()))
}

// wrong returns a code that is not a code of n now.
func (f *totpFixture) wrong(t *testing.T, n mfasvc.NewTOTP) string {
	t.Helper()

	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(n.Secret)
	if err != nil {
		t.Fatalf("the secret is not base32: %v", err)
	}

	now := totp.StepOf(f.clock.now())

	for _, c := range []string{"000000", "111111", "222222", "333333"} {
		if c != totp.Code(raw, now-1) && c != totp.Code(raw, now) && c != totp.Code(raw, now+1) {
			return c
		}
	}

	t.Fatal("no wrong code")

	return ""
}

// enroll makes a pending factor for alice with a new enrollment code.
func (f *totpFixture) enroll(t *testing.T) mfasvc.NewTOTP {
	t.Helper()

	n, err := f.svc.Enroll(t.Context(), person(alice), mustIssue(t, f.codes, f.admin).Text)
	if err != nil {
		t.Fatalf("enroll: %v", err)
	}

	return n
}

// in returns the input of a confirm of alice.
func in(id, code string, generation uint64) mfasvc.ConfirmTOTPInput {
	return mfasvc.ConfirmTOTPInput{ID: id, Code: code, Generation: generation}
}

// wantTOTPRefusals fails unless the log holds n refusals, each a denial.
func (f *totpFixture) wantTOTPRefusals(t *testing.T, n int, outcome audit.Outcome) {
	t.Helper()

	got := f.entries(t, mfasvc.ActionTOTPRefused)
	if len(got) != n {
		t.Fatalf("refusal entries = %d, want %d", len(got), n)
	}

	for _, e := range got {
		if e.Outcome != outcome {
			t.Errorf("outcome = %q, want %q", e.Outcome, outcome)
		}
	}
}

// TestTotpEnrollWithCode covers the first factor of a person: the enrollment
// code gives a pending factor, and the first code of the app makes it active,
// ends the sessions of the person and works once.
func TestTotpEnrollWithCode(t *testing.T) {
	t.Parallel()

	f := newTOTPFixture(t, nil)
	n := f.enroll(t)

	if got := n.ExpiresAt.Sub(f.clock.now()); got != mfasvc.TOTPPendingLife {
		t.Errorf("life of the pending factor = %s, want %s", got, mfasvc.TOTPPendingLife)
	}

	if _, err := f.store.TOTP(t.Context(), alice); !errors.Is(err, stepup.ErrNotFound) {
		t.Fatalf("active factor before the confirm: %v, want ErrNotFound", err)
	}

	code := f.code(t, n)

	g, err := f.svc.Confirm(t.Context(), person(alice), in(n.ID, code, 1))
	if err != nil || g != 2 {
		t.Fatalf("confirm = generation %d, %v; want 2", g, err)
	}

	state, err := f.store.PrincipalState(t.Context(), alice)
	if err != nil || state.Generation != g {
		t.Errorf("stored generation = %d, %v; want %d", state.Generation, err, g)
	}

	refused := base(f.clock.now(), "principal:"+alice)
	refused.Outcome = audit.OutcomeDenied

	err = f.store.AcceptSignInStep(t.Context(), stepup.TOTPRef{PersonID: alice, ID: n.ID},
		totp.StepOf(f.clock.now()), f.clock.now(), refused)
	if !errors.Is(err, stepup.ErrUsed) {
		t.Errorf("the code of the confirm at a sign-in: %v, want ErrUsed", err)
	}

	for _, action := range []string{mfasvc.ActionTOTPEnrolled, mfasvc.ActionTOTPConfirmed} {
		got := f.entries(t, action)
		if len(got) != 1 || got[0].Changes[0].New != n.ID {
			t.Errorf("%s entries = %+v, want one that names the factor", action, got)
		}
	}
}

// TestTOTPEnrollNeedsAProof proves that a session alone enrolls no factor, and
// that a code does not replace the fresh step of a person with a factor.
func TestTOTPEnrollNeedsAProof(t *testing.T) {
	t.Parallel()

	f := newTOTPFixture(t, nil)

	if _, err := f.svc.Enroll(t.Context(), person(alice), ""); !errors.Is(err, mfa.ErrFreshStep) {
		t.Fatalf("enroll with no proof = %v, want ErrFreshStep", err)
	}

	if _, err := f.svc.Enroll(t.Context(), person(alice), "ABCD"); !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
		t.Fatalf("enroll with a wrong code = %v, want ErrSecondFactorFailed", err)
	}

	n := f.enroll(t)
	if _, err := f.svc.Confirm(t.Context(), person(alice), in(n.ID, f.code(t, n), 1)); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	issued := mustIssue(t, f.codes, f.admin)
	if _, err := f.svc.Enroll(t.Context(), person(alice), issued.Text); !errors.Is(err, mfa.ErrFreshStep) {
		t.Fatalf("enroll with a code and a factor = %v, want ErrFreshStep", err)
	}

	if open, err := f.codes.Status(t.Context(), f.admin, alice); err != nil || open.ID != issued.ID {
		t.Errorf("the refusal spent the code: %v", err)
	}

	f.wantTOTPRefusals(t, 2, audit.OutcomeDenied)

	fresh := person(alice)
	fresh.Fresh = true

	if _, err := f.svc.Enroll(t.Context(), fresh, ""); err != nil {
		t.Errorf("enroll with a fresh step: %v", err)
	}
}

// TestTOTPConfirmRefusals sends each confirm that must change nothing.
func TestTOTPConfirmRefusals(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		send func(t *testing.T, f *totpFixture, n mfasvc.NewTOTP) error
		want error
	}{
		{"wrong code", func(t *testing.T, f *totpFixture, n mfasvc.NewTOTP) error {
			t.Helper()

			return confirm(t, f, person(alice), in(n.ID, f.wrong(t, n), 1))
		}, mfasvc.ErrSecondFactorFailed},
		{"code of another form", func(t *testing.T, f *totpFixture, n mfasvc.NewTOTP) error {
			t.Helper()

			return confirm(t, f, person(alice), in(n.ID, "12345\n", 1))
		}, mfasvc.ErrSecondFactorFailed},
		{"another factor", func(t *testing.T, f *totpFixture, n mfasvc.NewTOTP) error {
			t.Helper()

			return confirm(t, f, person(alice), in("tot-other", f.code(t, n), 1))
		}, mfasvc.ErrSecondFactorFailed},
		{"another person", func(t *testing.T, f *totpFixture, n mfasvc.NewTOTP) error {
			t.Helper()

			return confirm(t, f, person(issuer), in(n.ID, f.code(t, n), 1))
		}, mfasvc.ErrSecondFactorFailed},
		{"expired", func(t *testing.T, f *totpFixture, n mfasvc.NewTOTP) error {
			t.Helper()
			f.clock.add(mfasvc.TOTPPendingLife + totp.Step)

			return confirm(t, f, person(alice), in(n.ID, f.code(t, n), 1))
		}, mfasvc.ErrSecondFactorFailed},
		{"ended sign-in", func(t *testing.T, f *totpFixture, n mfasvc.NewTOTP) error {
			t.Helper()

			return confirm(t, f, person(alice), in(n.ID, f.code(t, n), 7))
		}, session.ErrGenerationChanged},
		{"no generation", func(t *testing.T, f *totpFixture, n mfasvc.NewTOTP) error {
			t.Helper()

			return confirm(t, f, person(alice), in(n.ID, f.code(t, n), 0))
		}, session.ErrGenerationChanged},
		{"no session", func(t *testing.T, f *totpFixture, n mfasvc.NewTOTP) error {
			t.Helper()

			a := person(alice)
			a.SessionID = ""

			return confirm(t, f, a, in(n.ID, f.code(t, n), 1))
		}, mfa.ErrWrongPerson},
		{"no person", func(t *testing.T, f *totpFixture, n mfasvc.NewTOTP) error {
			t.Helper()

			a := person(alice)
			a.PrincipalID = ""

			return confirm(t, f, a, in(n.ID, f.code(t, n), 1))
		}, mfa.ErrWrongPerson},
		{"no actor", func(t *testing.T, f *totpFixture, n mfasvc.NewTOTP) error {
			t.Helper()

			return confirm(t, f, nil, in(n.ID, f.code(t, n), 1))
		}, mfasvc.ErrMissingActor},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newTOTPFixture(t, nil)
			n := f.enroll(t)

			if err := tc.send(t, f, n); !errors.Is(err, tc.want) {
				t.Fatalf("confirm = %v, want %v", err, tc.want)
			}

			if _, err := f.store.TOTP(t.Context(), alice); !errors.Is(err, stepup.ErrNotFound) {
				t.Errorf("active factor after the refusal: %v, want ErrNotFound", err)
			}

			f.wantTOTPRefusals(t, 1, audit.OutcomeDenied)
		})
	}
}

// confirm returns the error of a confirm.
func confirm(t *testing.T, f *totpFixture, a *mfasvc.Actor, c mfasvc.ConfirmTOTPInput) error {
	t.Helper()

	_, err := f.svc.Confirm(t.Context(), a, c)

	return err
}

// TestTOTPConfirmLocksAfterWrongCodes proves that the wrong codes of a confirm
// lock the factors of the person, and that a good code then changes nothing.
func TestTOTPConfirmLocksAfterWrongCodes(t *testing.T) {
	t.Parallel()

	f := newTOTPFixture(t, nil)
	n := f.enroll(t)
	wrong := f.wrong(t, n)

	// The use of the enrollment code is the first of the 10 attempts.
	for range 9 {
		if err := confirm(t, f, person(alice), in(n.ID, wrong, 1)); !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
			t.Fatalf("wrong code = %v, want ErrSecondFactorFailed", err)
		}
	}

	if err := confirm(t, f, person(alice), in(n.ID, f.code(t, n), 1)); !errors.Is(err, mfasvc.ErrSecondFactorFailed) {
		t.Fatalf("good code after the lock = %v, want ErrSecondFactorFailed", err)
	}
}

// TestTOTPConfirmAfterAnotherFactor proves that a pending factor does not
// become active with no fresh step when the person got a passkey after the
// enroll.
func TestTOTPConfirmAfterAnotherFactor(t *testing.T) {
	t.Parallel()

	f := newTOTPFixture(t, func(cfg *mfasvc.TOTPEnrollmentConfig) {
		cfg.Passkeys = laterPasskey{after: new(int)}
	})
	n := f.enroll(t)

	if err := confirm(t, f, person(alice), in(n.ID, f.code(t, n), 1)); !errors.Is(err, mfa.ErrFreshStep) {
		t.Fatalf("confirm with a new passkey = %v, want ErrFreshStep", err)
	}

	f.wantTOTPRefusals(t, 1, audit.OutcomeDenied)
}

// laterPasskey answers no passkey at the first read and one after it.
type laterPasskey struct{ after *int }

func (p laterPasskey) Passkeys(context.Context, string) ([]mfa.Passkey, error) {
	*p.after++
	if *p.after == 1 {
		return nil, nil
	}

	return make([]mfa.Passkey, 1), nil
}

// downPasskeys cannot read a passkey.
type downPasskeys struct{}

func (downPasskeys) Passkeys(context.Context, string) ([]mfa.Passkey, error) {
	return nil, errStoreDown
}

// TestTOTPEnrollFailsClosed proves that a store that cannot tell the factors of
// the person gives no factor.
func TestTOTPEnrollFailsClosed(t *testing.T) {
	t.Parallel()

	f := newTOTPFixture(t, func(cfg *mfasvc.TOTPEnrollmentConfig) { cfg.Passkeys = downPasskeys{} })
	issued := mustIssue(t, f.codes, f.admin)

	if _, err := f.svc.Enroll(t.Context(), person(alice), issued.Text); !errors.Is(err, mfa.ErrUnavailable) {
		t.Fatalf("enroll = %v, want ErrUnavailable", err)
	}

	if err := confirm(t, f, person(alice), in("tot-x", "123456", 1)); !errors.Is(err, mfa.ErrUnavailable) {
		t.Fatalf("confirm = %v, want ErrUnavailable", err)
	}

	f.wantTOTPRefusals(t, 2, audit.OutcomeFailure)
}

// TestNewTOTPEnrollmentNeedsEachPort proves that no required port may be nil.
func TestNewTOTPEnrollmentNeedsEachPort(t *testing.T) {
	t.Parallel()

	f := newTOTPFixture(t, nil)
	full := func() mfasvc.TOTPEnrollmentConfig {
		return mfasvc.TOTPEnrollmentConfig{
			TOTP: f.store, Passkeys: f.store, Codes: &totp.Codes{}, Enrollment: f.codes, Audit: f.store,
			Locks: f.store, Now: nil, Log: nil,
		}
	}

	for name, drop := range map[string]func(cfg *mfasvc.TOTPEnrollmentConfig){
		"TOTP store": func(cfg *mfasvc.TOTPEnrollmentConfig) { cfg.TOTP = nil },
		"passkeys":   func(cfg *mfasvc.TOTPEnrollmentConfig) { cfg.Passkeys = nil },
		"codes":      func(cfg *mfasvc.TOTPEnrollmentConfig) { cfg.Codes = nil },
		"enrollment": func(cfg *mfasvc.TOTPEnrollmentConfig) { cfg.Enrollment = nil },
		"audit":      func(cfg *mfasvc.TOTPEnrollmentConfig) { cfg.Audit = nil },
		"locks":      func(cfg *mfasvc.TOTPEnrollmentConfig) { cfg.Locks = nil },
	} {
		cfg := full()
		drop(&cfg)

		if _, err := mfasvc.NewTOTPEnrollment(cfg); !errors.Is(err, mfasvc.ErrMissingDependency) {
			t.Errorf("no %s: %v, want ErrMissingDependency", name, err)
		}
	}

	if _, err := mfasvc.NewTOTPEnrollment(full()); err != nil {
		t.Errorf("full config: %v", err)
	}
}
