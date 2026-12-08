package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// Maker names the maker of a token. ID is the stable ID of the principal that
// made the token, or empty when the maker was no principal (a bootstrap admin
// token or the host operator). Subject is a label: it never names the maker
// of a token whose maker has an ID, because a principal that is removed and
// made again with the same subject has a new ID.
type Maker struct {
	ID      string
	Subject string
}

// CanActAs reports whether the maker still has an act-as path to the
// principal principalID: principal:manage-tokens on the principal, through a
// grant on the principal or on an object that holds it, directly or through a
// group. The subject of a bootstrap admin token holds every action by a code
// rule, so it has a path when the maker has no ID. A maker with an ID is read
// by that ID only: a maker that is not a principal any more and a maker that
// is disabled have no path, also when another principal now has the same
// subject. A maker with no ID and no bootstrap subject has no path.
// accesstoken.Service reads it to revoke a service token whose maker lost the
// last path. A principal ID that does not parse
// returns ErrInvalid: the caller cannot decide, so it keeps the token and
// refuses its use.
func (s *Service) CanActAs(ctx context.Context, maker Maker, principalID string) (bool, error) {
	// Defense in depth: accesstoken.Service.RevokeLostMakers strips the
	// request cache too. This guard stays so that no caller, also not the
	// check at the use of a token, can decide on the subjects or the custom
	// roles that an earlier decision of the same request cached before a
	// change.
	ctx = WithoutRequestCache(ctx)

	obj, err := identity.ParsePrincipalObject(principalID)
	if err != nil {
		return false, fmt.Errorf("%w: principal %q: %w", ErrInvalid, principalID, err)
	}

	if maker.ID == "" {
		return slices.Contains(s.bootstrap, maker.Subject), nil
	}

	p, err := s.directory.GetPrincipal(ctx, maker.ID)
	if errors.Is(err, principal.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("read the maker %q: %w", maker.ID, err)
	}

	if !p.DisabledAt.IsZero() {
		return false, nil
	}

	caller := identity.Principal{
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{},
		Subject: p.Subject, DisplayName: p.DisplayName, Admin: false,
		TokenID: "", TokenExpiresAt: time.Time{}, Kind: identity.Kind(p.Kind),
		Credential: "", JobID: "",
	}

	err = s.authz.Authorize(ctx, caller, identity.ActionPrincipalManageTokens, obj)

	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, identity.ErrDenied):
		return false, nil
	default:
		return false, fmt.Errorf("decide %s of %q on %s: %w",
			identity.ActionPrincipalManageTokens, maker.ID, obj.String(), err)
	}
}
