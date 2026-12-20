package access_test

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestGrantOfJobActionsNeedsTheGranterToHoldThem is a hostile test of the
// escalation check for the job actions that a custom role can hold:
// unit:run-apply, unit:run-destroy and unit:write-back. A granter with a
// custom role that manages access but does not hold the action is refused
// when it grants a role that holds it, on a namespace, with ErrEscalation. The
// same granter with the action is allowed, so the refusal comes from that
// action alone. Each row fails when the check skips its action.
func TestGrantOfJobActionsNeedsTheGranterToHoldThem(t *testing.T) {
	t.Parallel()

	ns := identity.NamespaceObject("acme")
	jobActions := []identity.Action{
		identity.ActionUnitRunApply,
		identity.ActionUnitRunDestroy,
		identity.ActionUnitWriteBack,
	}

	cases := []struct {
		name string
		// held are the actions of the role of the granter, added to
		// namespace:manage-access.
		held []identity.Action
		// given are the actions of the role that the granter grants.
		given []identity.Action
		want  error
	}{
		{"no run-apply, grants run-apply", nil, jobActions[:1], access.ErrEscalation},
		{"no run-destroy, grants run-destroy", nil, jobActions[1:2], access.ErrEscalation},
		{"no write-back, grants write-back", nil, jobActions[2:], access.ErrEscalation},
		{"no job action, grants all three", nil, jobActions, access.ErrEscalation},
		{"all but run-apply, grants all three", jobActions[1:], jobActions, access.ErrEscalation},
		{
			"all but run-destroy, grants all three",
			[]identity.Action{jobActions[0], jobActions[2]},
			jobActions,
			access.ErrEscalation,
		},
		{"all but write-back, grants all three", jobActions[:2], jobActions, access.ErrEscalation},
		{"run-apply, grants run-apply", jobActions[:1], jobActions[:1], nil},
		{"run-destroy, grants run-destroy", jobActions[1:2], jobActions[1:2], nil},
		{"write-back, grants write-back", jobActions[2:], jobActions[2:], nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := newFixture(t)
			ctx := t.Context()
			lead := f.person(t, "lead")
			f.person(t, "target")

			held := append([]identity.Action{identity.ActionNamespaceManageAccess}, tc.held...)

			leadRole, err := f.svc.CreateRole(ctx, testEntry(), admin(), access.RoleInput{
				Name: "lead", Description: "", Actions: held,
			})
			if err != nil {
				t.Fatalf("create the role of the granter: %v", err)
			}

			givenRole, err := f.svc.CreateRole(ctx, testEntry(), admin(), access.RoleInput{
				Name: "runner", Description: "", Actions: tc.given,
			})
			if err != nil {
				t.Fatalf("create the given role: %v", err)
			}

			f.grant(t, prn("lead"), leadRole.ID, ns)

			_, err = f.svc.Grant(ctx, testEntry(), lead, access.GrantInput{
				ExpiresAt: nil, Object: ns, Role: givenRole.ID, Subject: prn("target"),
			})

			switch {
			case tc.want == nil && err != nil:
				t.Fatalf("grant = %v, want nil", err)
			case tc.want != nil && !errors.Is(err, tc.want):
				t.Fatalf("grant = %v, want %v", err, tc.want)
			default:
			}
		})
	}
}
