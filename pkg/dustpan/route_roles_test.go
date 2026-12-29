package dustpan_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
)

// noRoleAction says why no role of a person holds an action, and under which
// path the routes with that action are. A route with the action under another
// path is a problem: its caller can be a person.
type noRoleAction struct {
	path   string
	reason string
}

// actionsOfNoRole lists the actions of served routes that no role of a person
// holds, each with the reason. A route with any other action that no role of a
// person holds fails TestEveryRouteActionHasAHolder. Without that test, such a
// route works for the bootstrap token only, and each person gets a refusal.
func actionsOfNoRole() map[identity.Action]noRoleAction {
	return map[identity.Action]noRoleAction{
		identity.ActionRunnerJoin: {
			path: "/runner/v1/", reason: "the credential is a join token, never a person",
		},
		identity.ActionRunnerClaim: {
			path: "/runner/v1/", reason: "the credential is a runner key or the key of a job session, never a person",
		},
		identity.ActionServerOfferFirstAdministrator: {
			path: "/api/server/first-administrator",
			reason: "only the bootstrap token offers the first administrator, " +
				"before a person has a role",
		},
		identity.ActionNamespaceBreakGateError: {
			path: "/api/dustpan/v1/namespaces/{namespace}/decision-records/",
			reason: "a pass for a gate in error is an exception, so a namespace gives the action " +
				"with a custom role and no built-in role holds it",
		},
	}
}

// checkRouteHolders returns one text for each action of a route that no person
// can hold and that is not in reasons, and for each entry of reasons that is
// not needed.
func checkRouteHolders(reasons map[identity.Action]noRoleAction, facts ...routeFacts) []string {
	var problems []string

	declared := map[identity.Action]bool{}

	for _, f := range facts {
		for pattern, actions := range routeActions(f) {
			for _, action := range actions {
				declared[action] = true

				if !exempt(reasons, pattern, action) && !personHolds(action) {
					problems = append(problems, fmt.Sprintf(
						"%s: no role of a person holds the action %s: classify it in the family table of pkg/access, "+
							"or give the reason in actionsOfNoRole", pattern, action,
					))
				}
			}
		}
	}

	for action, entry := range reasons {
		switch {
		case strings.TrimSpace(entry.reason) == "":
			problems = append(problems, fmt.Sprintf("actionsOfNoRole: %s has no reason", action))
		case !declared[action]:
			problems = append(problems, fmt.Sprintf("actionsOfNoRole: no route declares %s", action))
		case personHolds(action):
			problems = append(problems, fmt.Sprintf("actionsOfNoRole: a role holds %s", action))
		default:
		}
	}

	slices.Sort(problems)

	return slices.Compact(problems)
}

// exempt reports whether reasons gives a reason for action on the route of
// pattern, which has the form "GET /path".
func exempt(reasons map[identity.Action]noRoleAction, pattern string, action identity.Action) bool {
	entry, listed := reasons[action]
	_, path, _ := strings.Cut(pattern, " ")

	return listed && strings.HasPrefix(path, entry.path)
}

// routeActions returns the actions of each route of a server: the actions of
// its row and the actions of its operation in the REST API.
func routeActions(f routeFacts) map[string][]identity.Action {
	out := map[string][]identity.Action{}

	for _, row := range f.declarations {
		out[row.Pattern] = append(out[row.Pattern], row.Actions...)
	}

	for i := range f.operations {
		pattern := f.operations[i].Method + " " + f.operations[i].Path
		for _, action := range f.operations[i].Actions {
			out[pattern] = append(out[pattern], identity.Action(action))
		}
	}

	return out
}

// personHolds reports whether a person can use action: a built-in role of a
// person gives it, or every signed-in principal has it with no grant.
func personHolds(action identity.Action) bool {
	if family, ok := access.FamilyOf(action); ok && family == access.FamilySelf {
		return true
	}

	return rolesGive(access.BuiltInRoles(), action)
}

// rolesGive reports whether one of roles gives action to a person. The
// authorizer denies an action of no family before it reads a role, so a role
// that lists such an action does not give it. The server gives the housekeeping
// roles to its own principals, and the agent roles to the agent.
func rolesGive(roles []access.Role, action identity.Action) bool {
	if _, classified := access.FamilyOf(action); !classified {
		return false
	}

	return slices.ContainsFunc(roles, func(role access.Role) bool {
		return !strings.HasPrefix(role.ID, "housekeeping-") && !strings.HasPrefix(role.ID, "agent-tools") &&
			role.Has(action)
	})
}

// TestRolesGive proves that a role that lists an action does not count when a
// person gets no use of it.
func TestRolesGive(t *testing.T) {
	t.Parallel()

	const unknown identity.Action = "unit:zz-new"

	for name, tc := range map[string]struct {
		role   string
		action identity.Action
		want   bool
	}{
		"a role of a person":                  {role: access.RoleViewer, action: identity.ActionUnitRead, want: true},
		"a role that lists an unknown action": {role: access.RoleViewer, action: unknown, want: false},
		"a role of the agent":                 {role: access.RoleAgentTools, action: identity.ActionUnitRead, want: false},
		"a role of a housekeeping principal":  {role: access.RoleHousekeepingBlobSweep, action: identity.ActionUnitRead, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			role, ok := access.BuiltInRole(tc.role)
			if !ok {
				t.Fatalf("no built-in role %q", tc.role)
			}

			role.Actions = []identity.Action{tc.action}
			if got := rolesGive([]access.Role{role}, tc.action); got != tc.want {
				t.Errorf("rolesGive = %t, want %t", got, tc.want)
			}
		})
	}
}

// TestEveryRouteActionHasAHolder proves that a person with a role can use each
// served route: a built-in role of a person holds every action that a route
// declares, or the action is in actionsOfNoRole with its reason.
func TestEveryRouteActionHasAHolder(t *testing.T) {
	t.Parallel()

	if problems := checkRouteHolders(actionsOfNoRole(), allShapes(t)...); len(problems) > 0 {
		t.Fatalf("routes that break the rule:\n%s", strings.Join(problems, "\n"))
	}
}

// TestRouteHolderCheckFailsOnAMutation proves that the check refuses each way
// that a served action can have no holder.
func TestRouteHolderCheckFailsOnAMutation(t *testing.T) {
	t.Parallel()

	const unknown identity.Action = "unit:zz-new"

	base := factsOf(t, newEveryModuleServer(t))

	addRow := func(action identity.Action) routeFacts {
		return mutate(base, func(f *routeFacts) {
			f.declarations = append(f.declarations, dustpan.RouteDeclaration{
				Adapter: "tfe", Pattern: "GET /api/v2/zz", Scope: dustpan.RouteScopeSignedIn,
				EnforcedFields: []string{"Actions"}, Actions: []identity.Action{action},
			})
		})
	}

	tests := []struct {
		name    string
		reasons map[identity.Action]noRoleAction
		facts   routeFacts
		want    string
	}{
		{
			name: "a tool route with an action of no family", reasons: actionsOfNoRole(),
			facts: addRow(unknown),
			want:  "GET /api/v2/zz: no role of a person holds the action unit:zz-new",
		},
		{
			name: "a REST route with an action of no family", reasons: actionsOfNoRole(),
			facts: mutate(base, func(f *routeFacts) {
				f.operations = append(
					f.operations,
					operationOf("zzNew", "/api/dustpan/v1/zz", []string{string(unknown)}),
				)
			}),
			want: "GET /api/dustpan/v1/zz: no role of a person holds the action unit:zz-new",
		},
		{
			name: "an action that only a housekeeping role holds", reasons: actionsOfNoRole(),
			facts: addRow(identity.ActionServerSweepBlobs),
			want:  "no role of a person holds the action " + string(identity.ActionServerSweepBlobs),
		},
		{
			name: "a runner action on a route of a person", reasons: actionsOfNoRole(),
			facts: addRow(identity.ActionRunnerClaim),
			want:  "GET /api/v2/zz: no role of a person holds the action runner:claim",
		},
		{
			name: "a runner action with no written reason", reasons: withoutReason(identity.ActionRunnerClaim),
			facts: base,
			want:  "no role of a person holds the action runner:claim",
		},
		{
			name: "an empty reason", reasons: withReason(identity.ActionRunnerClaim, " "),
			facts: base,
			want:  "actionsOfNoRole: runner:claim has no reason",
		},
		{
			name: "a reason for an action of no route", reasons: withReason(unknown, "a reason"),
			facts: base,
			want:  "actionsOfNoRole: no route declares unit:zz-new",
		},
		{
			name: "a reason for an action that a role holds", reasons: withReason(identity.ActionUnitRead, "a reason"),
			facts: base,
			want:  "actionsOfNoRole: a role holds unit:read",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			problems := strings.Join(checkRouteHolders(tt.reasons, tt.facts), "\n")
			if !strings.Contains(problems, tt.want) {
				t.Fatalf("want a problem that holds %q, got:\n%s", tt.want, problems)
			}
		})
	}
}

// withReason returns a copy of actionsOfNoRole with the reason of action.
func withReason(action identity.Action, reason string) map[identity.Action]noRoleAction {
	out := actionsOfNoRole()
	out[action] = noRoleAction{path: "/", reason: reason}

	return out
}

// withoutReason returns a copy of actionsOfNoRole without action.
func withoutReason(action identity.Action) map[identity.Action]noRoleAction {
	out := actionsOfNoRole()
	delete(out, action)

	return out
}
