package job

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
)

// errUndecided marks a denial that the authorizer did not give: the authorizer
// failed, so the housekeeping run treats the answer as a denial.
var errUndecided = errors.New("the authorizer could not decide")

// checkHousekeepingIdentity returns an error that wraps ErrInvalid when a
// housekeeping service has no principal or no authorizer. A service has no
// default principal and no fallback.
func checkHousekeepingIdentity(p identity.Principal, authz identity.Authorizer) error {
	if p.Subject == "" {
		return fmt.Errorf("%w: housekeeping principal", ErrInvalid)
	}

	if authz == nil {
		return fmt.Errorf("%w: authorizer", ErrInvalid)
	}

	return nil
}

// authorizeHousekeeping asks authz whether p may do action on obj. It returns
// nil for an allow. It returns an error that wraps identity.ErrDenied for a
// denial, and for an authorizer that fails: an unknown answer is a denial.
func authorizeHousekeeping(
	ctx context.Context,
	authz identity.Authorizer,
	p identity.Principal,
	action identity.Action,
	obj identity.Object,
) error {
	err := authz.Authorize(ctx, p, action, obj)
	if err == nil {
		return nil
	}

	if errors.Is(err, identity.ErrDenied) {
		return fmt.Errorf("%s may not %s: %w", p.Subject, action, err)
	}

	return fmt.Errorf("%s may not %s: %w: %w: %w", p.Subject, action, identity.ErrDenied, errUndecided, err)
}

// deniedReason returns the text that says why a housekeeping run of subject
// changed nothing after authorizeHousekeeping returned err. It holds no text
// of err, which can hold a line break or more text than an audit reason takes.
func deniedReason(subject string, action identity.Action, err error) string {
	if errors.Is(err, errUndecided) {
		return fmt.Sprintf("denied: the authorizer could not decide for %s and %s", subject, action)
	}

	return fmt.Sprintf("denied: %s may not %s", subject, action)
}
