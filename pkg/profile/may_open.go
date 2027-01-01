package profile

import (
	"context"
	"errors"

	"opendustpan.org/opendustpan/pkg/identity"
)

// MayOpen reports whether the caller holds profile:open on the object of
// the profile that t names. A denial is false with no error and writes no audit entry: the
// caller uses the answer to choose what to show, and refuses nothing. Any
// other error of the authorizer is an error, so the caller fails closed.
func (s *Service) MayOpen(ctx context.Context, a *Actor, t Target) (bool, error) {
	_, err := s.findBy(ctx, quiet{Authorizer: s.authz}, a, t, identity.ActionProfileOpen)
	if err == nil {
		return true, nil
	}

	if errors.Is(err, identity.ErrDenied) {
		return false, nil
	}

	return false, err
}
