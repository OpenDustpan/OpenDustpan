package dustpan_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/identity"
)

// actionsOfNoRole lists the actions of served routes that no role of a person
// holds, each with the reason. A route with any other action that no role of a
// person holds fails TestEveryRouteActionHasAHolder. Without that test, such a
// route works for the bootstrap token only, and each person gets a refusal.
//
//nolint:gochecknoglobals // A fixed table; Go has no constant maps.
var actionsOfNoRole = map[identity.Action]string{
	identity.ActionRunnerJoin:  "the credential is a join token, never a person",
	identity.ActionRunnerClaim: "the credential is a runner key or the key of a job session, never a person",
	identity.ActionServerOfferFirstAdministrator: "only the bootstrap token offers the first administrator, " +
		"before a person has a role",
}

// checkRouteHolders returns one text for each action of a route that no person
// can hold and that is not in reasons, and for each entry of reasons that is
// not needed.
func checkRouteHolders(reasons map[identity.Action]string, facts ...routeFacts) []string {
	var problems []string

	declared := map[identity.Action]bool{}

	for _, f := range facts {
		for pattern, actions := range routeActions(f) {
			for _, action := range actions {
				declared[action] = true

				if _, listed := reasons[action]; !listed && !personHolds(action) {
					problems = append(problems, fmt.Sprintf(
						"%s: no role of a person holds the action %s: classify it in the family table of pkg/access, "+
							"or give the reason in actionsOfNoRole", pattern, action,
					))
				}
			}
		}
	}

	for action, reason := range reasons {
		switch {
		case strings.TrimSpace(reason) == "":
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

// personHolds reports whether a person can hold action: a built-in role that is
// not a housekeeping role holds it, or every signed-in principal has it with no
// grant. The server gives the housekeeping roles to its own principals.
func personHolds(action identity.Action) bool {
	if family, ok := access.FamilyOf(action); ok && family == access.FamilySelf {
		return true
	}

	return slices.ContainsFunc(access.BuiltInRoles(), func(role access.Role) bool {
		return !strings.HasPrefix(role.ID, "housekeeping-") && role.Has(action)
	})
}

// TestEveryRouteActionHasAHolder proves that a person with a role can use each
// served route: a built-in role of a person holds every action that a route
// declares, or the action is in actionsOfNoRole with its reason.
func TestEveryRouteActionHasAHolder(t *testing.T) {
	t.Parallel()

	if problems := checkRouteHolders(actionsOfNoRole, allShapes(t)...); len(problems) > 0 {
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
		reasons map[identity.Action]string
		facts   routeFacts
		want    string
	}{
		{
			name: "a tool route with an action of no family", reasons: actionsOfNoRole,
			facts: addRow(unknown),
			want:  "GET /api/v2/zz: no role of a person holds the action unit:zz-new",
		},
		{
			name: "a REST route with an action of no family", reasons: actionsOfNoRole,
			facts: mutate(base, func(f *routeFacts) {
				f.operations = append(
					f.operations,
					operationOf("zzNew", "/api/dustpan/v1/zz", []string{string(unknown)}),
				)
			}),
			want: "GET /api/dustpan/v1/zz: no role of a person holds the action unit:zz-new",
		},
		{
			name: "an action that only a housekeeping role holds", reasons: actionsOfNoRole,
			facts: addRow(identity.ActionServerSweepBlobs),
			want:  "no role of a person holds the action " + string(identity.ActionServerSweepBlobs),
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
func withReason(action identity.Action, reason string) map[identity.Action]string {
	out := maps.Clone(actionsOfNoRole)
	out[action] = reason

	return out
}

// withoutReason returns a copy of actionsOfNoRole without action.
func withoutReason(action identity.Action) map[identity.Action]string {
	out := maps.Clone(actionsOfNoRole)
	delete(out, action)

	return out
}
