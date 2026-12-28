package access

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
)

// ErrNoTrustDecision reports a grant that leaves a group protected with no
// decision on the trust of the group, while the group has members from the
// identity provider or is trusted.
var ErrNoTrustDecision = errors.New("the grant needs a decision on the trust of the group")

// errNotReachReads reports a store whose write gives no reads for the reach.
var errNotReachReads = fmt.Errorf(
	"%w: the store passed reads that do not implement access.ReachReads", identity.ErrDenied,
)

// ErrTrustDecisionDenied reports a grant with a decision on the trust of the
// group that the caller may not make. The error also wraps the refusal of the
// action or of the reach.
var ErrTrustDecisionDenied = errors.New("the caller may not decide the trust of the group")

// ErrProtectionUnreadable reports a grant that the server refused because it
// could not read the trust or the protection of the group. The caller is not the
// cause.
var ErrProtectionUnreadable = errors.New("the server could not read the trust or the protection of the group")

// WithTrustDecisions returns a copy of s that takes a decision on the trust of
// a group with a grant. fresh asks for a fresh authentication. A Service
// without it refuses each decision with principal.ErrNoGroupTrust.
func (s *Service) WithTrustDecisions(fresh freshstep.Guard) *Service {
	out := *s
	out.trustFresh = fresh

	return &out
}

// GrantWithTrust is Grant for a request that decides the trust of the group in
// too: true trusts the identity provider for the group, and false ends the
// trust. The members of the group stay. The grant and the decision commit
// together. A nil decision is Grant.
//
// A decision that changes the trust needs what a trust change needs: a fresh
// authentication, server:manage-sign-in, and a reach that covers the reach of
// the group with the new grant.
func (s *Service) GrantWithTrust(
	ctx context.Context, e audit.Entry, granter identity.Principal, in GrantInput, decision *bool,
) (Grant, error) {
	g, _, err := grantWithReference(ctx, s, e, granter, decidedInput{GrantInput: in, decision: decision})

	return g, err
}

// decidedInput is the input of a grant with the decision on the trust of its
// group. A nil decision is no decision.
type decidedInput struct {
	GrantInput

	decision *bool
}

// moreActions returns the actions that in needs beside the action of a grant.
func (in decidedInput) moreActions() []identity.Action {
	if in.decision == nil {
		return nil
	}

	return []identity.Action{identity.ActionServerManageSignIn}
}

// grantedRole returns the role of the grant in, after the check of its trust
// decision.
func (s *Service) grantedRole(ctx context.Context, granter identity.Principal, in decidedInput) (Role, error) {
	if err := s.checkTrustDecision(ctx, granter, in); err != nil {
		return Role{}, err
	}

	return s.GetRole(ctx, in.Role)
}

// checkTrustDecision refuses a decision that no write can apply, and asks for a
// fresh authentication.
func (s *Service) checkTrustDecision(
	ctx context.Context, granter identity.Principal, in decidedInput,
) error {
	if in.decision == nil {
		return nil
	}

	if !protectable(in.Subject, in.Object) {
		return fmt.Errorf(
			"%w: a trust decision goes with a grant to a group on the installation or on a principal of it", ErrInvalid,
		)
	}

	if s.trustFresh.IsZero() {
		return principal.ErrNoGroupTrust
	}

	// Defense in depth: the route asks for the fresh step too. This check
	// stays so that a new caller of the Service cannot skip it.
	return s.trustFresh.Require(ctx, granter.Subject)
}

// protectable reports whether a grant to subject on obj can make a group
// protected: a grant inside a namespace is confined to it.
func protectable(subject Subject, obj identity.Object) bool {
	return subject.Kind == SubjectGroup && obj.Namespace() == ""
}

// trustDecisionCheck returns the check that the grant g with decision runs in
// its write. With no decision, it refuses a grant that leaves the group
// protected when the group has members from the identity provider that no
// person decided on, or when a person trusted the group for a smaller reach.
//
// The check reads the group, its members and its grants in the write
// transaction, so a membership and a trust that commit first count.
func (s *Service) trustDecisionCheck(
	ctx context.Context, granter identity.Principal, g Grant, decision *bool,
) GrantCheck {
	if !protectable(g.Subject, g.Object) {
		return func(context.Context, GrantReads) error { return nil }
	}

	w := *s
	w.snapshotReach(ctx)
	s = &w

	// The route asks for server:manage-access only, so no other layer asks the
	// limits for the action of the decision.
	limit := s.decisionLimit(ctx, granter, decision)

	return func(ctx context.Context, r GrantReads) error {
		reads, ok := r.(ReachReads)
		if !ok {
			return errNotReachReads
		}

		trust, managed, err := reads.GroupTrustState(ctx, g.Subject.ID)
		if err != nil {
			return groupReadRefusal(g.Subject.ID, fmt.Errorf("read the trust of the group: %w", err))
		}

		if decision == nil {
			if !trust.Trusted() && !managed {
				return nil
			}

			return s.needsNoDecision(ctx, reads, g, trust)
		}

		if !trust.Trusted() && !*decision {
			return nil
		}

		after := grantedReads{ReachReads: reads, grant: g}

		return cmp.Or(
			trustDecisionRefusal(g.Subject.ID, limit), s.mayDecide(ctx, granter, after, decisionTarget(decision)),
		)
	}
}

// decisionLimit returns the refusal of the access limits for a decision on the
// trust of a group, or nil. No decision asks for nothing.
func (s *Service) decisionLimit(ctx context.Context, granter identity.Principal, decision *bool) error {
	if decision == nil {
		return nil
	}

	return s.installationLimit(ctx, granter, identity.ActionServerManageSignIn)
}

// decisionTarget returns how the check of decision reads the reach of the group.
// A trust gives that reach to the identity provider, so it counts a disabled
// principal: an enable makes the reach larger again. The end of a trust gives
// nothing.
func decisionTarget(decision *bool) readGroupTarget {
	if decision != nil && *decision {
		return GroupTargetReachOf
	}

	return groupReachNow
}

// mayDecide refuses a decision of granter that changes the trust of the group of
// the grant in after, unless granter holds what a trust change needs. The reach
// of the group counts the new grant. The reach of granter does not, or a member
// of the group would hold the role that the grant is about to give. read gives
// the reach of the group.
func (s *Service) mayDecide(
	ctx context.Context, granter identity.Principal, after grantedReads, read readGroupTarget,
) error {
	if granter.Admin {
		return nil
	}

	server := identity.ServerObject()
	chain := []identity.Object{server}
	group, _ := s.within(ctx, after, server, chain)
	w, ctx := s.within(ctx, after.ReachReads, server, chain)

	// Defense in depth: this check asks for the action in the write. It does not
	// rely on the check of the escalation, or on a check of the route.
	err := manageSignIn(granter)(ctx, w)
	if err == nil {
		err = w.coverGroup(ctx, granter, after.grant.Subject.ID, groupTarget{reach: group.reach, read: read})
	}

	return trustDecisionRefusal(after.grant.Subject.ID, err)
}

// trustDecisionRefusal gives cause the meaning that it has for a decision on the
// trust of the group groupID. A nil cause is no refusal.
func trustDecisionRefusal(groupID string, cause error) error {
	if cause == nil {
		return nil
	}

	if errors.Is(cause, identity.ErrDenied) || errors.Is(cause, ErrEscalation) {
		return fmt.Errorf("%w %q: %w", ErrTrustDecisionDenied, groupID, cause)
	}

	// A failed read refuses the write, and says nothing about the caller.
	return fmt.Errorf("check the decision on the trust of the group %q: %w", groupID, cause)
}

// needsNoDecision returns ErrNoTrustDecision when g needs a decision. trust is
// the trust of the group of g, which is trusted or has a member from the
// identity provider.
func (s *Service) needsNoDecision(ctx context.Context, reads ReachReads, g Grant, trust principal.GroupTrust) error {
	after, err := s.protectedInWrite(ctx, grantedReads{ReachReads: reads, grant: g}, g.Subject.ID)
	if err != nil || !after {
		return err
	}

	if !trust.Trusted() {
		before, err := s.protectedInWrite(ctx, reads, g.Subject.ID)
		if err != nil || before {
			return err
		}
	}

	return fmt.Errorf(
		`%w: the grant leaves the group %q protected and the identity provider can manage its members; `+
			`send "trustIdentityProvider" with true or false`, ErrNoTrustDecision, g.Subject.ID,
	)
}

// protectedInWrite reports whether the group groupID is protected, with the
// reads of a write transaction. It fails closed: an error refuses the write.
func (s *Service) protectedInWrite(ctx context.Context, reads ReachReads, groupID string) (bool, error) {
	server := identity.ServerObject()
	w, ctx := s.within(ctx, reads, server, []identity.Object{server})

	if err := w.reachReady(); err != nil {
		return false, groupReadRefusal(groupID, err)
	}

	protected, err := Protected(ctx, w.reach, groupID)
	if err != nil {
		return false, groupReadRefusal(groupID, fmt.Errorf("read the protection of the group: %w", err))
	}

	return protected, nil
}

// groupReadRefusal refuses a grant when the server cannot read the trust or the
// protection of the group. cause may hold driver detail, so an adapter shows the
// text of ErrProtectionUnreadable only.
func groupReadRefusal(groupID string, cause error) error {
	return fmt.Errorf("%w %q: %w: %w", ErrProtectionUnreadable, groupID, identity.ErrDenied, cause)
}

// grantedReads are the reads of a write transaction with the grant that the
// write is about to store.
type grantedReads struct {
	ReachReads

	grant Grant
}

// GrantsOf implements GrantReads.
func (r grantedReads) GrantsOf(ctx context.Context, subject Subject) ([]Grant, error) {
	grants, err := r.ReachReads.GrantsOf(ctx, subject)
	if err != nil {
		return nil, fmt.Errorf("read the grants of %s: %w", subject.String(), err)
	}

	if subject != r.grant.Subject {
		return grants, nil
	}

	return append(slices.Clone(grants), r.grant), nil
}

// grantWrite holds what the write of a grant needs beside the grant.
type grantWrite struct {
	decision *bool
	check    GrantCheck
	fence    namespace.Fence
}

// storeGrant writes g, and with a decision the trust of its group in the same
// transaction.
func (s *Service) storeGrant(ctx context.Context, e audit.Entry, g Grant, w grantWrite) error {
	entry := grantChange(e, g.CreatedAt, w.fence, GrantRef(g))
	if w.decision == nil {
		return s.store.CreateGrant(ctx, g, w.fence, entry, w.check)
	}

	var trust principal.GroupTrust

	if *w.decision {
		set, err := principal.NewGroupTrust(g.CreatedBy, g.CreatedAt)
		if err != nil {
			return fmt.Errorf("trust the identity provider for the group: %w", err)
		}

		trust = set
	}

	trustEntry := change(e, g.CreatedAt, principal.GroupRef(g.Subject.ID))
	trustEntry.Action = string(identity.ActionServerManageSignIn)

	return s.store.CreateGrantWithTrust(ctx, g, TrustDecision{Entry: trustEntry, Trust: trust}, entry, w.check)
}
