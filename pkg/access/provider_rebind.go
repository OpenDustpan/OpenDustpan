package access

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ProviderRebindCheck returns the check that a rebind of a sign-in provider
// runs in its write transaction. After a rebind, whoever controls the new
// directory can sign in as each person of the provider and can fill the groups
// that the provider maps. So the caller must hold server:manage-sign-in and
// the whole reach of each of these principals and groups.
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

// coverHolders refuses when the reach of caller does not cover the reach of
// each of the principals and of the groups.
func (s *Service) coverHolders(ctx context.Context, caller identity.Principal, principals, groups []string) error {
	for _, id := range principals {
		check, err := s.missingReachActions(ctx, caller, id)
		if refusal := refuseReach(ctx, id, check, err); refusal != nil {
			return fmt.Errorf("%w: %w", identity.ErrDenied, refusal)
		}
	}

	for _, id := range groups {
		if err := s.coverGroup(ctx, caller, id); err != nil {
			return fmt.Errorf("%w: %w", identity.ErrDenied, err)
		}
	}

	return nil
}
