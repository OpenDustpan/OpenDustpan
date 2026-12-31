package cedargo_test

import (
	"context"
	"errors"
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
		"unless with a condition that is never true": {
			"", `if context.source.protected && context.plan.available then false else !context.plan.available`, planOnly,
		},
		"a whole group": {
			"context.plan.available && (if context.source.protected then context.plan else context.plan).destroy > 0",
			"", planOnly,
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
				Version:  gate.SchemaVersion{Subject: string(gate.PointChangePlanned), Major: 1, Minor: 1},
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
				Version:  gate.SchemaVersion{Subject: string(gate.PointChangePlanned), Major: 1, Minor: 1},
				PathSets: nil,
			}

			var facts gate.Facts

			facts.Schema = schema.Version
			request := gate.Request{
				ID: "r", Principal: "ada", Groups: nil, Action: string(gate.PointChangePlanned),
				Resource: identity.NamespaceObject("acme"), Facts: &facts, Access: nil,
			}

			// An analysis that takes each path does not end before the limit of the test binary.
			e := cedargo.New()
			if _, err := e.NeededGroups(t.Context(), schema, p); err != nil {
				t.Fatal(err)
			}

			set := gate.PolicySet{Schema: schema, Policies: []gate.Policy{p}}
			if _, err := e.Evaluate(t.Context(), set, []gate.Request{request}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestUncheckedNamesOnlyUnknownGroups has a gate that puts whole groups in an if. The
// cost is known, so the answer names the plan only.
func TestUncheckedNamesOnlyUnknownGroups(t *testing.T) {
	t.Parallel()

	const whole = "(if context.cost.available then context.plan else context.plan)"

	for _, condition := range []string{
		"context.plan.available && " + whole + ".destroy > 0",
		"(context.cost.available || context.plan.available) && context.plan.available && " + whole + ".available",
	} {
		answers, err := cedargo.New().Evaluate(t.Context(), knownCost(condition), []gate.Request{costRequest()})
		if err != nil || len(answers) != 1 {
			t.Fatalf("Evaluate(%s) = %v, %v", condition, answers, err)
		}

		if got := answers[0].Unchecked[knownCostID()]; !slices.Equal(got, []gate.Group{gate.GroupPlan}) {
			t.Errorf("unchecked groups of %s = %v, want the plan", condition, got)
		}
	}
}

// TestUncheckedNamesUnknownPaths has a gate that reads a path set of a change with no
// list of paths.
func TestUncheckedNamesUnknownPaths(t *testing.T) {
	t.Parallel()

	set := knownCost(`context.paths.available && context.paths.touches["network"]`)
	set.Schema.PathSets = []gate.ID{"network"}

	answers, err := cedargo.New().Evaluate(t.Context(), set, []gate.Request{costRequest()})
	if err != nil || len(answers) != 1 {
		t.Fatalf("Evaluate = %v, %v", answers, err)
	}

	if got := answers[0].Unchecked[knownCostID()]; !slices.Equal(got, []gate.Group{gate.GroupPaths}) {
		t.Errorf("unchecked groups = %v, want the paths", got)
	}
}

// endingContext is a context that ends after its error was read left times.
type endingContext struct{ left int }

func (*endingContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func (*endingContext) Done() <-chan struct{} { return nil }

func (*endingContext) Value(any) any { return nil }

func (c *endingContext) Err() error {
	c.left--
	if c.left < 0 {
		return context.Canceled
	}

	return nil
}

// TestEvaluateStopsBetweenTwoGates proves that the search for unchecked facts ends with
// the context. Evaluate reads the context two times before that search.
func TestEvaluateStopsBetweenTwoGates(t *testing.T) {
	t.Parallel()

	ctx := &endingContext{left: 2}

	_, err := cedargo.New().Evaluate(ctx, knownCost("context.plan.available"), []gate.Request{costRequest()})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "did not check") {
		t.Fatalf("Evaluate() = %v, want the end of the context in the search", err)
	}
}

func plannedVersion() gate.SchemaVersion {
	return gate.SchemaVersion{Subject: string(gate.PointChangePlanned), Major: 1, Minor: 1}
}

func knownCostID() gate.PolicyID {
	return gate.PolicyID{Scope: gate.NamespaceScope("acme"), ID: "g"}
}

// knownCost returns a policy set with one gate.
func knownCost(condition string) gate.PolicySet {
	return gate.PolicySet{
		Schema: gate.Schema{Version: plannedVersion(), PathSets: nil},
		Policies: []gate.Policy{{
			ID: knownCostID(), Version: 1, Kind: gate.PolicyGate, Point: gate.PointChangePlanned,
			Condition: condition, Unless: "", Text: "",
		}},
	}
}

// costRequest returns a request with a known cost and an unknown plan.
func costRequest() gate.Request {
	var facts gate.Facts

	facts.Schema, facts.Cost.Available = plannedVersion(), true

	return gate.Request{
		ID: "r", Principal: "ada", Groups: nil, Action: string(gate.PointChangePlanned),
		Resource: identity.NamespaceObject("acme"), Facts: &facts, Access: nil,
	}
}

// TestUncheckedNamesBothUnknownGroups needs both the cost and the plan. A known
// source decides the first part. The paths no longer matter, but the branches
// still use the whole plan.
func TestUncheckedNamesBothUnknownGroups(t *testing.T) {
	t.Parallel()

	const condition = "(!context.source.protected || context.plan.available || context.paths.available) && " +
		"context.cost.available && context.plan.available && " +
		"(if context.cost.available then context.plan else context.plan).destroy > 0"

	req := costRequest()
	req.Facts.Cost.Available = false

	answers, err := cedargo.New().Evaluate(t.Context(), knownCost(condition), []gate.Request{req})
	if err != nil || len(answers) != 1 {
		t.Fatalf("Evaluate = %v, %v", answers, err)
	}

	want := []gate.Group{gate.GroupCost, gate.GroupPlan}
	if got := answers[0].Unchecked[knownCostID()]; !slices.Equal(got, want) {
		t.Errorf("unchecked groups = %v, want %v", got, want)
	}
}
