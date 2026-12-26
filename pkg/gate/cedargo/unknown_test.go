package cedargo_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
	"opendustpan.org/opendustpan/pkg/identity"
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

// TestAnalysisOfUnknownFactsEnds proves that a gate of the maximum size with nested parts
// costs a time that a person does not see. An analysis that visits a part two times at
// each level would not end.
func TestAnalysisOfUnknownFactsEnds(t *testing.T) {
	t.Parallel()

	const plan = "context.plan.available"

	nestings := map[string][2]string{
		"if in the condition": {"(if ", " then false else true)"},
		"if in then":          {"(if " + plan + " then ", " else false)"},
		"if in else":          {"(if " + plan + " then false else ", ")"},
		"not":                 {"!(", ")"},
		"and":                 {"(" + plan + " && ", ")"},
		"or":                  {"(" + plan + " || ", ")"},
	}

	for name, part := range nestings {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			depth := (gate.MaxConditionBytes - 2*len(plan) - 4) / (len(part[0]) + len(part[1]))

			var p gate.Policy

			p.ID = gate.PolicyID{Scope: gate.NamespaceScope("acme"), ID: "g"}
			p.Version, p.Kind, p.Point = 1, gate.PolicyGate, gate.PointChangePlanned
			p.Condition = strings.Repeat(part[0], depth) + plan + strings.Repeat(part[1], depth) + " && " + plan

			schema := gate.Schema{
				Version:  gate.SchemaVersion{Subject: string(gate.PointChangePlanned), Major: 1, Minor: 0},
				PathSets: nil,
			}

			var facts gate.Facts

			facts.Schema = schema.Version
			request := gate.Request{
				ID: "r", Principal: "ada", Groups: nil, Action: string(gate.PointChangePlanned),
				Resource: identity.NamespaceObject("acme"), Facts: &facts, Access: nil,
			}

			done := make(chan error, 1)

			go func() {
				e := cedargo.New()

				_, err := e.NeededGroups(t.Context(), schema, p)
				if err == nil {
					_, err = e.Evaluate(
						t.Context(),
						gate.PolicySet{Schema: schema, Policies: []gate.Policy{p}},
						[]gate.Request{request},
					)
				}

				done <- err
			}()

			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(20 * time.Second):
				t.Fatalf("the analysis of %d levels did not end", depth)
			}
		})
	}
}
