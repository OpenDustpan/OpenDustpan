package principal

import (
	"fmt"
	"time"
)

// NewSignInPerson returns the person of the first sign-in of the account
// in.Subject at an identity provider, with a new ID, no grant and no group. It
// stores nothing: the caller stores the person in the transaction that decides
// its kind, so that no record exists before the decision. It does not read
// in.Create. It returns ErrInvalid or ErrReservedSubject for a value that is not
// valid.
func (s *Service) NewSignInPerson(in SignInInput) (Principal, error) {
	// Defense in depth: SignInPrincipal refuses the source too, and Validate
	// refuses a reserved subject. This check stays so that a caller that skips
	// SignInPrincipal never makes a record of the server.
	if in.Source == SourceBuiltin {
		return Principal{}, fmt.Errorf("%w: a sign-in cannot use the source builtin", ErrReservedSubject)
	}

	p := s.signInPerson(in)
	if err := p.Validate(); err != nil {
		return Principal{}, err
	}

	return p, nil
}

// signInPerson returns the person of a first sign-in. The caller validates it.
func (s *Service) signInPerson(in SignInInput) Principal {
	at := s.Now()

	return Principal{
		CreatedAt:   at,
		UpdatedAt:   at,
		DisabledAt:  time.Time{},
		ID:          s.newID(principalIDPrefix),
		Subject:     in.Subject,
		DisplayName: signInDisplayName(in),
		Kind:        KindPerson,
		Source:      in.Source,
		Namespace:   "", GroupCount: 0, BreakGlass: false, name: "",
	}
}
