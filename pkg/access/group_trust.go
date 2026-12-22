package access

import (
	"context"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// GroupTrustCheck implements principal.GroupReach. A trusted group takes
// members from the identity provider, so the caller gives the identity
// provider the right to hand out the whole reach of the group: the grants of
// the group and the reach of each service principal that they let a member act
// as. The caller must hold all of it.
//
// The check reads the grants, the roles and the principals in the write
// transaction, so a grant that commits first counts.
func (s *Service) GroupTrustCheck(
	ctx context.Context, caller identity.Principal, groupID string,
) principal.MemberCheck {
	return s.inWriteReachCheck(ctx, caller, groupID, manageSignIn(caller))
}

// manageSignIn returns the rule that caller holds server:manage-sign-in, with
// the reads of a write transaction.
func manageSignIn(caller identity.Principal) func(ctx context.Context, w *Service) error {
	return func(ctx context.Context, w *Service) error {
		return w.authz.Authorize(ctx, caller, identity.ActionServerManageSignIn, identity.ServerObject())
	}
}

// GroupOpenCheck implements principal.GroupReach. The closed switch stops
// the identity provider in each group, also in a trusted group and while full
// sync is on. A caller that opens the group gives the identity provider the
// right to hand out the reach of the group.
func (s *Service) GroupOpenCheck(
	ctx context.Context, caller identity.Principal, groupID string,
) principal.MemberCheck {
	return s.inWriteReachCheck(ctx, caller, groupID, func(ctx context.Context, w *Service) error {
		err := w.authz.Authorize(ctx, caller, identity.ActionServerManageGroups, identity.ServerObject())
		if err != nil {
			return err
		}

		// Defense in depth: the cover check that runs after this function
		// refuses with no reach ports and on a failed read too; these two
		// refusals stay so that the group never counts as not protected, and
		// they do not rely on the cover check.
		if err = w.reachReady(); err != nil {
			return groupReachRefusal(groupID, nil, err)
		}

		protected, err := Protected(ctx, w.reach, groupID)
		if err != nil {
			return groupReachRefusal(groupID, nil, fmt.Errorf("read the protection of the group: %w", err))
		}

		if !protected {
			return nil
		}

		return w.authz.Authorize(ctx, caller, identity.ActionServerManageSignIn, identity.ServerObject())
	})
}

// inWriteReachCheck returns a check that runs authorize and the cover check of
// the group groupID with the reads of the write transaction.
func (s *Service) inWriteReachCheck(
	ctx context.Context, caller identity.Principal, groupID string,
	authorize func(ctx context.Context, w *Service) error,
) principal.MemberCheck {
	if !caller.Admin {
		w := *s
		w.snapshotReach(ctx)
		s = &w
	}

	return func(ctx context.Context, r principal.GroupReads) error {
		if caller.Admin {
			return nil
		}

		reads, ok := r.(ReachReads)
		if !ok {
			return errNotReachReads
		}

		return s.coverInWrite(ctx, caller, groupID, reads, authorize)
	}
}

// coverInWrite runs authorize and the cover check of the group groupID with the
// reads of a write transaction.
func (s *Service) coverInWrite(
	ctx context.Context, caller identity.Principal, groupID string, reads ReachReads,
	authorize func(ctx context.Context, w *Service) error,
) error {
	server := identity.ServerObject()
	w, ctx := s.within(ctx, reads, server, []identity.Object{server})

	// Defense in depth: the route authorized the action before the write. This
	// check does not rely on it: a revoke that commits first counts.
	if err := authorize(ctx, w); err != nil {
		return err
	}

	return w.coverGroup(ctx, caller, groupID, w.reach)
}

// coverGroup refuses when the reach of caller does not cover the reach of the
// group groupID, which the ports of groupReach give. It fails closed: a missing port, a caller with no principal
// record and a failed read refuse.
func (s *Service) coverGroup(
	ctx context.Context, caller identity.Principal, groupID string, groupReach ReachConfig,
) error {
	if err := s.reachReady(); err != nil {
		return groupReachRefusal(groupID, nil, err)
	}

	p, err := s.directory.GetPrincipalBySubject(ctx, caller.Subject)
	if err != nil {
		return groupReachRefusal(groupID, nil, fmt.Errorf("read the principal of the caller: %w", err))
	}

	holder, err := ReachOf(ctx, s.reach, p.ID)
	if err != nil {
		return groupReachRefusal(groupID, nil, fmt.Errorf("read the reach of the caller: %w", err))
	}

	target, err := GroupReachOf(ctx, groupReach, groupID)
	if err != nil {
		return groupReachRefusal(groupID, nil, fmt.Errorf("read the reach of the group: %w", err))
	}

	proof, missing, err := newCoverProof(ctx, holder, target)
	if err != nil || len(missing) > 0 {
		return groupReachRefusal(groupID, missing, err)
	}

	// Defense in depth: the missing actions above are empty only when the
	// compare approved the reach. This check stays so that a new caller cannot
	// skip the proof.
	if err := requireCoverProof(proof); err != nil {
		return groupReachRefusal(groupID, nil, err)
	}

	return nil
}

// groupReachRefusal returns the refusal of a trust change of the group
// groupID. Its text never holds cause, which may hold driver detail. missing
// holds the actions that the caller does not hold, for the audit entry.
func groupReachRefusal(groupID string, missing []HeldAction, cause error) error {
	return &principalReachError{
		text:    fmt.Sprintf("the reach of group %q is not inside the reach of the caller", groupID),
		missing: slices.Clone(missing), cause: cause,
	}
}
