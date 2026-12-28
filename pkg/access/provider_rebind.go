package access

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ProviderRebindCheck returns the check that a change of who answers for the
// people of a sign-in provider runs in its write transaction: a create, a
// change of a setting that decides who signs in, and an enable. After it,
// whoever controls the identity provider can sign in as each person of the
// provider and can fill the groups that the provider maps. So the caller must
// hold server:manage-sign-in and the whole reach of each of these principals
// and groups.
//
// The check reads the grants, the roles and the principals in the write
// transaction, so a change that commits first counts. It fails closed: a
// missing port, a caller with no principal record and a failed read refuse.
func (s *Service) ProviderRebindCheck(
	ctx context.Context, caller identity.Principal,
) func(ctx context.Context, r principal.GroupReads, principals, groups []string) error {
	if !caller.Admin {
		w := *s
		w.snapshotReach(ctx)
		s = &w
	}

	return func(ctx context.Context, r principal.GroupReads, principals, groups []string) error {
		if caller.Admin {
			return nil
		}

		reads, ok := r.(ReachReads)
		if !ok {
			return fmt.Errorf("%w: the store passed reads that do not implement access.ReachReads", identity.ErrDenied)
		}

		server := identity.ServerObject()
		w, ctx := s.within(ctx, reads, server, []identity.Object{server})

		// Defense in depth: the route authorized the action before the write.
		// This check does not rely on it: a revoke that commits first counts.
		if err := w.authz.Authorize(ctx, caller, identity.ActionServerManageSignIn, server); err != nil {
			return err
		}

		return w.coverHolders(ctx, caller, principals, groups)
	}
}

// ErrProviderReach reports a change of a sign-in provider whose people hold
// actions that the caller does not hold.
var ErrProviderReach = errors.New("the people of the sign-in provider hold actions that you do not hold, " +
	"so ask a person who holds them, or use the bootstrap administrator token")

// ErrProviderReachUnknown reports a change of a sign-in provider whose people
// have a reach that the server cannot read or compare.
var ErrProviderReachUnknown = errors.New("the server cannot check the actions of the people of the sign-in " +
	"provider, so nothing changed: send the request again, and examine the database when it fails again")

// providerReachError is the refusal of coverHolders. Its text names no
// principal and no group. The cause names the missing actions for the audit
// entry, and it may hold driver detail.
type providerReachError struct {
	cause error
}

// Error implements error.
func (e providerReachError) Error() string { return e.sentinel().Error() }

// Unwrap returns the sentinels of the refusal and the cause.
func (e providerReachError) Unwrap() []error {
	return []error{identity.ErrDenied, e.sentinel(), e.cause}
}

// sentinel returns ErrProviderReach when the caller lacks an action, and
// ErrProviderReachUnknown when a read or the compare failed.
func (e providerReachError) sentinel() error {
	if r, ok := errors.AsType[*principalReachError](e.cause); ok && len(r.missing) > 0 {
		return ErrProviderReach
	}

	return ErrProviderReachUnknown
}

// coverHolders refuses when the reach of caller does not cover the reach of
// each of the principals and of the groups. It reads the grants of each
// principal alone: the caller of coverHolders names each group of the
// principals. A disabled principal counts with each of its grants: a person can
// enable it again after the change, and whoever controls the identity provider
// then signs in as that principal.
func (s *Service) coverHolders(ctx context.Context, caller identity.Principal, principals, groups []string) error {
	for _, id := range principals {
		check, err := s.missingReachActions(ctx, caller, id, TargetReachOf)
		if refusal := refuseReach(ctx, id, check, err); refusal != nil {
			return providerReachError{cause: refusal}
		}
	}

	for _, id := range groups {
		if err := s.coverGroup(ctx, caller, id, groupTarget{reach: s.reach, read: GroupTargetReachOf}); err != nil {
			return providerReachError{cause: err}
		}
	}

	return nil
}
