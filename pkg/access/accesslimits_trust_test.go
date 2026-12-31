package access_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// markedWrites sets writing while the store runs the check of a write.
type markedWrites struct {
	access.Store

	writing *bool
}

func (s markedWrites) CreateGrantWithTrust(
	ctx context.Context, g access.Grant, d access.TrustDecision, e audit.Entry, check access.GrantCheck,
) error {
	*s.writing = true
	defer func() { *s.writing = false }()

	return s.Store.CreateGrantWithTrust(ctx, g, d, e, check)
}

// signInLimit refuses server:manage-sign-in with err. A nil err refuses nothing.
func signInLimit(err error, writing *bool) oneActionLimits {
	return oneActionLimits{
		refused: map[identity.Action]error{identity.ActionServerManageSignIn: err},
		asked:   new([]identity.Action), writing: writing,
	}
}

// TestAccessLimitHoldsForATrustDecisionInAGrant proves that a grant cannot change
// the trust of a group for a caller whom an access limit refuses
// server:manage-sign-in, the bootstrap administrator included. The route of the
// grant asks for server:manage-access only.
func TestAccessLimitHoldsForATrustDecisionInAGrant(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		limit           error
		trusted, decide bool
		want            error
		after           trustAndGrant
	}{
		"no limit":                           {nil, false, true, nil, trustAndGrant{true, true}},
		"trust under a limit":                {identity.ErrDenied, false, true, access.ErrTrustDecisionDenied, trustAndGrant{false, false}},
		"end the trust under a limit":        {identity.ErrDenied, true, false, access.ErrTrustDecisionDenied, trustAndGrant{true, false}},
		"a decision that changes nothing":    {identity.ErrDenied, false, false, nil, trustAndGrant{false, true}},
		"the limits cannot be read":          {errLimitStore, false, true, errLimitStore, trustAndGrant{false, false}},
		"no change, and the limits not read": {errLimitStore, false, false, nil, trustAndGrant{false, true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			g := f.group(t, "ops")
			f.providerMember(t, g, principal.MembershipStateActive)

			if tc.trusted {
				f.trust(t, g)
			}

			writing := false
			f.svc = f.serviceOverGrantStore(t, markedWrites{Store: f.store, writing: &writing})
			svc := decisions(t, f, false)
			svc.SetAccessLimits(signInLimit(tc.limit, &writing))

			in := grantTo(g, access.RoleInstallationOperator, identity.ServerObject())

			_, err := svc.GrantWithTrust(t.Context(), testEntry(), siteAdmin(), in, &tc.decide)
			if !errors.Is(err, tc.want) {
				t.Fatalf("grant with a decision = %v, want %v", err, tc.want)
			}

			if errors.Is(tc.want, errLimitStore) && errors.Is(err, access.ErrTrustDecisionDenied) {
				t.Errorf("a failed read of the limits = %v, want no refused decision", err)
			}

			got := trustAndGrant{trusted: isTrusted(t, f, g.ID), granted: f.holds(t, g, in.Role)}
			if got != tc.after {
				t.Errorf("group = %+v, want %+v", got, tc.after)
			}
		})
	}
}

// trustAndGrant is the trust of a group, and whether the grant of the test is
// stored.
type trustAndGrant struct{ trusted, granted bool }

// TestAccessLimitHoldsForTheOpenOfAProtectedGroup proves that a caller whom an
// access limit refuses server:manage-sign-in cannot open a protected group to the
// identity provider, and can open a group that is not protected.
func TestAccessLimitHoldsForTheOpenOfAProtectedGroup(t *testing.T) {
	t.Parallel()

	operator := access.RoleInstallationOperator

	for name, tc := range map[string]struct {
		limit  error
		role   string
		admin  bool
		opened bool
	}{
		"a protected group and no limit":            {nil, operator, false, true},
		"a protected group under a limit":           {identity.ErrDenied, operator, false, false},
		"the bootstrap administrator under a limit": {identity.ErrDenied, operator, true, false},
		"a harmless group under a limit":            {identity.ErrDenied, "", false, true},
		"the limits cannot be read":                 {errLimitStore, operator, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			group := f.group(t, "ops")
			f.closeGroup(t, group.ID)
			f.grantRole(t, group, tc.role)

			caller := f.person(t, "mia")
			role := f.customRole(t, identity.ActionServerManageGroups, identity.ActionServerManageSignIn)
			f.grant(t, prn("mia"), role.ID, identity.ServerObject())
			f.grantRole(t, prn("mia"), tc.role)

			if tc.admin {
				caller = siteAdmin()
			}

			writing := false
			f.svc.SetAccessLimits(signInLimit(tc.limit, &writing))

			open := false
			_, err := trustService(t, f, f.svc, f.store).UpdateGroup(t.Context(), testEntry(), caller, group.ID,
				principal.GroupUpdate{Name: nil, Description: nil, ClosedToIdentityProvider: &open})

			if (err == nil) != tc.opened || (!tc.opened && !errors.Is(err, tc.limit)) {
				t.Fatalf("open the group = %v, want opened = %t", err, tc.opened)
			}

			got, err := f.store.GetGroup(t.Context(), group.ID)
			if err != nil || got.ClosedToIdentityProvider == tc.opened {
				t.Fatalf("group = %+v, %v; want closed = %t", got, err, !tc.opened)
			}
		})
	}
}
