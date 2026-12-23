package access_test

import (
	"context"
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// errLimitStore is the failure of a read of the access limits.
var errLimitStore = errors.New("limits down")

// oneActionLimits refuses each action of refused with its error, and records
// what it was asked. A question during a write of the store is an error: the
// limits have a connection of their own.
type oneActionLimits struct {
	refused map[identity.Action]error
	asked   *[]identity.Action
	writing *bool
}

// errAskedInWrite is the answer to a question during a write.
var errAskedInWrite = errors.New("the limits were read in the write transaction")

func (l oneActionLimits) ProbeLimits(
	_ context.Context, _ identity.Principal, action identity.Action, _ identity.Object,
) error {
	*l.asked = append(*l.asked, action)

	if *l.writing {
		return errAskedInWrite
	}

	return l.refused[action]
}

// TestAccessLimitsHoldForTheChecksOfTheService proves that a site administrator
// whom an access limit holds back does not count as one: the change of a group
// that a limit names, a grant and a change of a role that need
// server:manage-access are refused, and a limit that cannot be read refuses too.
func TestAccessLimitsHoldForTheChecksOfTheService(t *testing.T) {
	t.Parallel()

	const manage = identity.ActionServerManageAccess

	for name, tc := range map[string]struct {
		refused map[identity.Action]error
		// group and role are the errors of the change of the group, and of the
		// grant and the change of the role.
		group, role error
	}{
		"no limit matches":         {nil, nil, nil},
		"manage access is limited": {map[identity.Action]error{manage: identity.ErrDenied}, access.ErrEscalation, access.ErrEscalation},
		"one other action is limited": {
			map[identity.Action]error{identity.ActionServerManageRoles: identity.ErrDenied}, access.ErrEscalation, nil,
		},
		"the limits cannot be read": {
			map[identity.Action]error{manage: errLimitStore}, errLimitStore, errLimitStore,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			root := f.person(t, "root")
			f.grant(t, access.Subject{Kind: access.SubjectPrincipal, ID: "prn-root"}, access.RoleSiteAdministrator,
				identity.ServerObject())
			f.person(t, "bob")

			readers := f.group(t, "readers")
			tokens := f.tokenRole(t, "tokens")

			writing := false
			store := &racingStore{Store: f.store, race: func() { writing = true }}

			svc := serviceWithLimitsOver(t, f, store, fakeLimits{
				lifted: map[limitKey]bool{
					{group: readers.ID, newName: "", change: principal.GroupChangeAddMember}: true,
				},
				kind: access.LimitKindAccessLimit,
				err:  nil,
			})

			var asked []identity.Action

			svc.SetAccessLimits(oneActionLimits{refused: tc.refused, asked: &asked, writing: &writing})

			err := svc.CheckGroupGrants(t.Context(), root, readers.ID, "", principal.GroupChangeAddMember)
			if !errors.Is(err, tc.group) {
				t.Errorf("change of the group = %v, want %v", err, tc.group)
			}

			asked = nil

			_, err = svc.UpdateRole(t.Context(), testEntry(), root, tokens.ID, access.RoleInput{
				Name: "tokens", Description: "changed", Actions: tokens.Actions,
			})
			if !errors.Is(err, tc.role) {
				t.Errorf("change of the role = %v, want %v", err, tc.role)
			}

			// The check of the role runs in the write transaction. It must use the
			// answer from before it: the limits have a connection of their own.
			if len(asked) != 1 {
				t.Errorf("change of the role asked for the limits of %v, want one question before the write", asked)
			}

			writing = false

			_, err = svc.Grant(t.Context(), testEntry(), root, access.GrantInput{
				ExpiresAt: nil, Object: identity.ServerObject(), Role: tokens.ID,
				Subject: access.Subject{Kind: access.SubjectPrincipal, ID: "prn-bob"},
			})
			if !errors.Is(err, tc.role) {
				t.Errorf("grant of the role = %v, want %v", err, tc.role)
			}
		})
	}
}
