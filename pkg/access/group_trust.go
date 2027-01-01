package access

import (
	"context"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// readGroupTarget reads the reach of a group that a trust change compares with
// the reach of the caller.
type readGroupTarget func(ctx context.Context, cfg ReachConfig, groupID string) (Reach, error)

// groupTarget is how a check reads the reach of a group: the function, and the
// ports that it reads. The ports can count a grant that the write is about to
// store.
type groupTarget struct {
	read  readGroupTarget
	reach ReachConfig
}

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
	return s.trustCheckOf(ctx, caller, groupID, GroupTargetReachOf)
}

// GroupTrustEndCheck implements principal.GroupReach. The end of a trust gives
// nothing that an enable of a principal can make larger. So the caller must
// cover what the group reaches now, and a disabled principal does not stop a
// cleanup.
func (s *Service) GroupTrustEndCheck(
	ctx context.Context, caller identity.Principal, groupID string,
) principal.MemberCheck {
	return s.trustCheckOf(ctx, caller, groupID, groupReachNow)
}

func (s *Service) trustCheckOf(
	ctx context.Context, caller identity.Principal, groupID string, read readGroupTarget,
) principal.MemberCheck {
	return s.inWriteReachCheck(ctx, caller, groupID, read, manageSignIn(caller))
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
// right to hand out the reach of the group. So a disabled principal counts, as
// in GroupTrustCheck.
func (s *Service) GroupOpenCheck(
	ctx context.Context, caller identity.Principal, groupID string,
) principal.MemberCheck {
	limit := s.installationLimit(ctx, caller, identity.ActionServerManageSignIn)

	check := s.inWriteReachCheck(ctx, caller, groupID, GroupTargetReachOf, func(ctx context.Context, w *Service) error {
		err := w.authz.Authorize(ctx, caller, identity.ActionServerManageGroups, identity.ServerObject())
		if err != nil {
			return err
		}

		protected, err := w.openGroupProtected(ctx, groupID)
		if err != nil {
			return err
		}

		if !protected {
			return nil
		}

		return w.authz.Authorize(ctx, caller, identity.ActionServerManageSignIn, identity.ServerObject())
	})

	if limit == nil {
		return check
	}

	return s.limitedOpenCheck(ctx, groupID, limit, check)
}

// limitedOpenCheck returns check for a caller whom the access limits refuse
// server:manage-sign-in with limit. It refuses the open of a protected group with
// limit. The route asks for server:manage-groups only, so no other layer asks the
// limits for this action. The limits hold for the bootstrap administrator too.
func (s *Service) limitedOpenCheck(
	ctx context.Context, groupID string, limit error, check principal.MemberCheck,
) principal.MemberCheck {
	o := *s
	o.snapshotReach(ctx)

	return func(ctx context.Context, r principal.GroupReads) error {
		reads, ok := r.(ReachReads)
		if !ok {
			return errNotReachReads
		}

		server := identity.ServerObject()
		w, inWrite := o.within(ctx, reads, server, []identity.Object{server})

		protected, err := w.openGroupProtected(inWrite, groupID)
		if err != nil {
			return err
		}

		if protected {
			return limit
		}

		return check(ctx, r)
	}
}

// openGroupProtected reports whether the group groupID reaches a protected
// action. It refuses when it cannot tell.
//
// Defense in depth: the cover check that runs after it refuses with no reach
// ports and on a failed read too. These two refusals stay so that the group
// never counts as not protected, and they do not rely on the cover check.
func (s *Service) openGroupProtected(ctx context.Context, groupID string) (bool, error) {
	if err := s.reachReady(); err != nil {
		return true, groupReachRefusal(groupID, nil, err)
	}

	protected, err := Protected(ctx, s.reach, groupID)
	if err != nil {
		return true, groupReachRefusal(groupID, nil, fmt.Errorf("read the protection of the group: %w", err))
	}

	return protected, nil
}

// inWriteReachCheck returns a check that runs authorize and the cover check of
// the group groupID, whose reach read returns, with the reads of the write
// transaction.
func (s *Service) inWriteReachCheck(
	ctx context.Context, caller identity.Principal, groupID string, read readGroupTarget,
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

		server := identity.ServerObject()
		w, ctx := s.within(ctx, reads, server, []identity.Object{server})

		// Defense in depth: the route authorized the action before the write.
		// This check does not rely on it: a revoke that commits first counts.
		if err := authorize(ctx, w); err != nil {
			return err
		}

		return w.coverGroup(ctx, caller, groupID, groupTarget{reach: w.reach, read: read})
	}
}

// coverGroup refuses when the reach of caller does not cover the reach of the
// group groupID, which from reads. It fails closed: a missing port, a caller
// with no principal record and a failed read refuse.
func (s *Service) coverGroup(
	ctx context.Context, caller identity.Principal, groupID string, from groupTarget,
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

	target, err := from.read(ctx, from.reach, groupID)
	if err != nil {
		return groupReachRefusal(groupID, nil, fmt.Errorf("read the reach of the group: %w", err))
	}

	proof, missing, err := newCoverProof(ctx, holder, target)
	if err != nil {
		return groupReachRefusal(groupID, nil, err)
	}

	if len(missing) > 0 {
		// The trust decides who gets the grants of the group. So a person who
		// can give the break-glass of a gate in error can also change the trust
		// of a group that holds it. Each other missing action refuses.
		left, err := s.withoutGrantableBreakGate(ctx, caller, slices.Clone(missing))
		if err != nil || len(left) > 0 {
			refusal := groupReachRefusal(groupID, missing, err)
			refusal.text += target.DisabledText(ctx, holder, missing)

			return refusal
		}

		// A new member also gets what the group reaches as a service principal,
		// and no grant of the group shows that. A grant of the group itself does
		// not help: a later revoke would leave the trust and the hidden path.
		if hidden := target.throughPrincipals(missing); len(hidden) > 0 {
			refusal := groupReachRefusal(groupID, missing, nil)
			refusal.text += target.DisabledText(ctx, holder, missing)

			return WithBreakGlassHint(ctx, refusal, holder, target, hidden)
		}

		return nil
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
func groupReachRefusal(groupID string, missing []HeldAction, cause error) *principalReachError {
	return &principalReachError{
		text:    fmt.Sprintf("the reach of group %q is not inside the reach of the caller", groupID),
		missing: slices.Clone(missing), cause: cause,
	}
}
