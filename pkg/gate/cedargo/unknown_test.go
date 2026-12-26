package cedargo_test

import (
	"slices"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
)

// TestNeededGroups proves which forms of a gate cannot match while a group of facts is
// unknown. A form that the engine cannot judge names no group.
func TestNeededGroups(t *testing.T) {
	t.Parallel()

	const (
		plan = "context.plan.available && context.plan.destroy > 0"
		cost = "context.cost.available && context.cost.deltaMonthly > 10"
	)

	planOnly := []gate.Group{gate.GroupPlan}

	for name, tc := range map[string]struct {
		condition, unless string
		want              []gate.Group
	}{
		"only a known plan":       {plan, "", planOnly},
		"nested not":              {"!(!(" + plan + "))", "", planOnly},
		"not of the unknown form": {"!(!context.plan.available || context.plan.destroy == 0)", "", planOnly},
		"not of a late unknown form": {
			`!(context.source.kind == "schedule" || !context.plan.available)`, "", planOnly,
		},
		"not that can match": {`!(context.source.kind == "schedule" && !context.plan.available)`, "", nil},
		"unless not a late known plan": {
			"", `!(context.source.kind == "schedule" && context.plan.available)`, planOnly,
		},
		"unless with two late forms": {
			"", `(context.source.kind == "schedule" || !context.plan.available) && !context.plan.available`, planOnly,
		},
		"unless if": {
			"", `if context.source.kind == "schedule" then !context.plan.available else !context.plan.available`, planOnly,
		},
		"plan and another fact":       {plan + ` && context.source.kind == "schedule"`, "", planOnly},
		"another fact and plan":       {`context.source.kind == "schedule" && ` + plan, "", planOnly},
		"plan and cost":               {plan + " && " + cost, "", []gate.Group{gate.GroupCost, gate.GroupPlan}},
		"plan or cost":                {plan + " || " + cost, "", nil},
		"both branches need the plan": {`if context.source.kind == "schedule" then ` + plan + " else " + plan, "", planOnly},
		"one branch needs the plan":   {`if context.source.kind == "schedule" then ` + plan + " else true", "", nil},
		"if that needs the plan": {
			"if context.source.protected && context.plan.available then context.plan.destroy == 0 else false", "", planOnly,
		},
		"else that needs the plan": {
			"if context.source.protected || !context.plan.available then false else context.plan.destroy == 0", "", planOnly,
		},
		"unless with one branch of the plan": {
			"", `if context.source.kind == "schedule" then !context.plan.available else false`, nil,
		},
		"unless with the other branch of the plan": {
			"", `if context.source.kind == "schedule" then false else !context.plan.available`, nil,
		},
		"unless holds an unknown plan":   {"", "!context.plan.available || context.plan.destroy == 0", planOnly},
		"unless or another fact":         {"", `context.source.kind == "schedule" || !context.plan.available`, planOnly},
		"unless and another fact":        {"", `context.source.kind == "schedule" && !context.plan.available`, nil},
		"unless with only a known plan":  {"", "context.plan.available && context.plan.destroy == 0", nil},
		"the safe form":                  {"!context.plan.available || context.plan.destroy > 0", "", nil},
		"another fact":                   {`context.source.kind == "schedule"`, "", nil},
		"a group of the principal":       {`principal in OpenDustpan::Group::"sre" && ` + plan, "", planOnly},
		"a type in the plan":             {`context.plan.available && context.plan.resourceTypes.contains("a")`, "", planOnly},
		"no condition":                   {"", "", nil},
		"a condition that never matches": {"false", "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var p gate.Policy

			p.ID = gate.PolicyID{Scope: gate.NamespaceScope("acme"), ID: "g"}
			p.Version, p.Kind, p.Point = 1, gate.PolicyGate, gate.PointChangePlanned
			p.Condition, p.Unless = tc.condition, tc.unless

			schema := gate.Schema{
				Version:  gate.SchemaVersion{Subject: string(gate.PointChangePlanned), Major: 1, Minor: 0},
				PathSets: nil,
			}

			got, err := cedargo.New().NeededGroups(t.Context(), schema, p)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("NeededGroups() = %v, %v, want %v", got, err, tc.want)
			}
		})
	}
}
