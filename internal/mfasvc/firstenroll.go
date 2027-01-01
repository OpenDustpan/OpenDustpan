package mfasvc

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/stepup"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

// FirstEnrollment lets a person with no second factor add the first one with an
// enrollment code in place of a fresh step. A person who has a factor always
// needs the fresh step: else an administrator who issues a code could add a
// factor to that account.
type FirstEnrollment struct {
	passkeys passkeyReader
	totp     stepup.TOTPStore
	persons  PrincipalReader
	codes    CodeUser
}

// NewFirstEnrollment returns a FirstEnrollment. It returns ErrMissingDependency for a
// dependency that is nil.
func NewFirstEnrollment(
	passkeys passkeyReader, factors stepup.TOTPStore, persons PrincipalReader, codes CodeUser,
) (*FirstEnrollment, error) {
	if passkeys == nil || factors == nil || persons == nil || codes == nil {
		return nil, fmt.Errorf("%w: passkeys, TOTP store, persons or enrollment codes", ErrMissingDependency)
	}

	return &FirstEnrollment{passkeys: passkeys, totp: factors, persons: persons, codes: codes}, nil
}

// AllowFirstEnrollment makes the service accept an enrollment code for the first
// passkey of a person with no factor. Without it, each registration needs a
// fresh step.
func (s *Service) AllowFirstEnrollment(f *FirstEnrollment) { s.first = f }

// MayAddFirst reports whether the person personID has no second factor and may
// add the first one with an enrollment code. It is false on a server that takes
// no codes. An error is never an answer that allows.
func (s *Service) MayAddFirst(ctx context.Context, personID string) (bool, error) {
	if s.first == nil || personID == "" {
		return false, nil
	}

	has, err := hasFactor(ctx, s.first.passkeys, s.first.totp, personID)
	if err != nil {
		return false, fmt.Errorf("%w: read the factors of the person: %w", mfa.ErrUnavailable, err)
	}

	return !has, nil
}

// checkProof refuses a caller with no fresh step, unless the person has no
// factor yet.
//
// Defense in depth: the HTTP adapter makes the same check. This check does not
// rely on it, so that a new caller of the service cannot skip it.
func (s *Service) checkProof(ctx context.Context, a *Actor, refused target) error {
	if a.Fresh {
		return s.refuseDemo(ctx, a, refused)
	}

	first, err := s.MayAddFirst(ctx, a.PrincipalID)
	if err != nil {
		return s.refuse(ctx, a.Entry, refused, "the factors cannot be read", err)
	}

	if !first {
		return s.refuse(ctx, a.Entry, refused, "no fresh step", mfa.ErrFreshStep)
	}

	p, err := s.first.persons.GetPrincipal(ctx, a.PrincipalID)
	if err != nil {
		return s.refuse(ctx, a.Entry, refused, "the person cannot be read",
			fmt.Errorf("%w: read the person: %w", mfa.ErrUnavailable, err))
	}

	// Defense in depth: the store issues no code for a break-glass account, and
	// such an account has a passkey, so it needs a fresh step. This check does
	// not rely on them.
	if p.BreakGlass {
		return s.refuse(ctx, a.Entry, refused, "the person is a break-glass account", ErrBreakGlassFactor)
	}

	return s.refuseDemo(ctx, a, refused)
}

// refuseDemo refuses the demo person, whose password is public. A password
// sign-in can give the demo person a fresh step, so the check runs with a fresh
// step too.
//
// Defense in depth: the stores refuse a code and a passkey of the demo person
// too. This check does not rely on them.
func (s *Service) refuseDemo(ctx context.Context, a *Actor, refused target) error {
	if s.first == nil {
		return nil
	}

	p, err := s.first.persons.GetPrincipal(ctx, a.PrincipalID)
	if err != nil {
		return s.refuse(ctx, a.Entry, refused, "the person cannot be read",
			fmt.Errorf("%w: read the person: %w", mfa.ErrUnavailable, err))
	}

	if p.Subject == principal.DemoSubject {
		return s.refuse(ctx, a.Entry, refused, "the person is the demo person", localuser.ErrDemoFixed)
	}

	return nil
}

// useCode takes the enrollment code of a caller with no fresh step. It runs
// after every other check and directly before the add, so that a ceremony that
// fails does not cost the person the code.
func (s *Service) useCode(ctx context.Context, a *Actor, refused target, code string) error {
	if a.Fresh {
		return nil
	}

	// Defense in depth: checkProof already refused a service that takes no
	// codes. This check stays so that no path adds a passkey without a proof.
	if s.first == nil {
		return s.refuse(ctx, a.Entry, refused, "no fresh step", mfa.ErrFreshStep)
	}

	// A request with no code gives no proof. It is not a wrong code, so it does
	// not count against the open code.
	if code == "" {
		return s.refuse(ctx, a.Entry, refused, "no fresh step and no enrollment code", mfa.ErrFreshStep)
	}

	return s.first.codes.Use(ctx, a, code)
}
