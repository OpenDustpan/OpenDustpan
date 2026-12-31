package cedargo_test

import (
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// wholeContexts returns conditions that give the whole context to each form of the
// policy language that takes a value. The first ones read an unknown count as 0.
func wholeContexts() map[string]string {
	return map[string]string{
		"if":                  "(if true then context else context).plan.destroy == 0",
		"if with one branch":  "(if context.plan.available then context else context).cost.deltaMonthly == 0",
		"nested if":           "(if true then (if true then context else context) else context).plan.destroy == 0",
		"record":              "{c: context}.c.plan.destroy == 0",
		"record in a record":  "{a: {b: context}}.a.b.plan.destroy == 0",
		"record with an if":   "(if true then {c: context} else {c: context}).c.plan.destroy == 0",
		"index of a record":   `{"c": context}["c"]["plan"]["destroy"] == 0`,
		"flag of an alias":    "{c: context}.c.plan.available && {c: context}.c.plan.destroy > 0",
		"path set":            `{c: context}.c.paths.touches["network"]`,
		"beside a named fact": "context.plan.available && {c: context}.c.cost.deltaMonthly == 0",
		"has":                 "context has plan",
		"has with a path":     "context has plan.destroy",
		"has on a record":     "{c: context} has c",
		"has on an alias":     "{c: context}.c has plan",
		"set":                 "[context].contains(context)",
		"set that is empty":   "![context].isEmpty()",
		"containsAll":         "[context].containsAll([context])",
		"containsAny":         "[context].containsAny([context])",
		"equal":               "context == context",
		"equal to a record":   `context == {"plan": context.plan}`,
		"not equal":           "context != context",
		"and":                 "context && true",
		"or":                  "context || true",
		"not":                 "!context",
		"condition of an if":  "if context then true else false",
		"in":                  "context in resource",
		"in with a set":       "principal in [context]",
		"is":                  "context is OpenDustpan::Principal",
		"is in":               "principal is OpenDustpan::Principal in context",
		"like":                `context like "*"`,
		"less":                "context < 1",
		"add":                 "context + 1 > 0",
		"negate":              "-context > 0",
		"extension function":  "ip(context).isLoopback()",
		"extension method":    `ip("127.0.0.1").isInRange(context)`,
		"tag":                 `resource.hasTag(context)`,
		"value of a tag":      `resource.getTag(context) == "a"`,
		"comment before":      "/* context.plan */ context == context",
		"space after":         "context . plan.available && context == context",
		"change alias":        `{"a": context}.a.change.inputKeys.contains("cidr")`,
		"paths alias":         `{"a": context}.a.paths.changed.contains("main.tf")`,
		"negated alias":       `!({"a": context}.a.change.inputKeys.contains("cidr"))`,
		"short-circuit or":    `true || ({"a": context}.a.paths.changed.contains("main.tf"))`,
		"short-circuit and":   `false && ({"a": context}.a.plan.destroy == 0)`,
	}
}

// TestCheckRefusesTheWholeContext proves that no gate can hide a fact behind another
// name for context, in either clause.
func TestCheckRefusesTheWholeContext(t *testing.T) {
	t.Parallel()

	for name, clause := range wholeContexts() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for _, p := range []gate.Policy{plannedGate(clause, ""), plannedGate("true", clause)} {
				diags, err := newEngine(t).Check(t.Context(), plannedWithPaths(), []gate.Policy{p})
				if err != nil || len(diags) != 1 {
					t.Errorf("Check(%q, %q) = %v, %v, want one diagnostic", p.Condition, p.Unless, diags, err)
				}
			}
		})
	}
}

// TestCheckNamesTheRuleOfTheWholeContext has the forms that each other rule of the
// engine accepts, so only the rule of the whole context can refuse them.
func TestCheckNamesTheRuleOfTheWholeContext(t *testing.T) {
	t.Parallel()

	for _, name := range []string{
		"if", "if with one branch", "nested if", "record", "record in a record", "record with an if",
		"index of a record", "flag of an alias", "path set", "beside a named fact",
		"set", "set that is empty", "containsAll", "containsAny", "equal", "not equal",
	} {
		p := plannedGate(wholeContexts()[name], "")

		diags, err := newEngine(t).Check(t.Context(), plannedWithPaths(), []gate.Policy{p})
		if err != nil || len(diags) != 1 || !strings.Contains(diags[0].Message, "directly after context") {
			t.Errorf("Check(%s) = %v, %v, want the text of the rule", name, diags, err)
		}
	}
}

// TestCheckRefusesAnotherNameForThePaths proves that a gate cannot read all path sets and
// name none. The store refuses the delete of a path set only when a gate names it.
func TestCheckRefusesAnotherNameForThePaths(t *testing.T) {
	t.Parallel()

	for name, clause := range map[string]string{
		"record": "{p: context.paths}.p.touches == {p: context.paths}.p.only",
		"if": "(if true then context.paths else context.paths).touches == " +
			"(if true then context.paths else context.paths).only",
		"set":             "[context.paths].contains(context.paths)",
		"record in a set": "[{p: context.paths}.p.touches].contains({p: context.paths}.p.only)",
		"equal":           "context.paths == context.paths",
		"index":           `{"p": context["paths"]}["p"]["only"] == {"p": context["paths"]}["p"]["touches"]`,
	} {
		for _, p := range []gate.Policy{
			plannedGate("context.paths.available && "+clause, ""),
			plannedGate("true", "context.paths.available && "+clause),
		} {
			diags, err := newEngine(t).Check(t.Context(), plannedWithPaths(), []gate.Policy{p})
			if err != nil || len(diags) != 1 || !strings.Contains(diags[0].Message, "directly after context.paths") {
				t.Errorf("Check(%s) = %v, %v, want the text of the rule", name, diags, err)
			}
		}
	}
}

// TestCheckAcceptsEachNamedFact has forms that put a named fact where the whole
// context may not be.
func TestCheckAcceptsEachNamedFact(t *testing.T) {
	t.Parallel()

	for _, clause := range []string{
		"context.plan.available && context.plan.destroy > 0",
		`context["plan"]["available"] && context["plan"].destroy > 0`,
		"context.plan.available && {p: context.plan}.p.destroy > 0",
		"context.plan.available && (if true then context.plan else context.plan).destroy > 0",
		`context.paths.available && context.paths.touches["network"]`,
		`context["paths"].available && !context["paths"]["only"]["network"]`,
		`["ci", "schedule"].contains(context.source.kind)`,
		`context.source.kind == "context"`,
		"true // context",
	} {
		diags, err := newEngine(t).Check(t.Context(), plannedWithPaths(), []gate.Policy{plannedGate(clause, "")})
		if err != nil || len(diags) != 0 {
			t.Errorf("Check(%s) = %v, %v, want no diagnostic", clause, diags, err)
		}
	}
}

// TestEvaluateRefusesAStoredWholeContext proves that Evaluate does not rely on the
// check at the save: a store can hold a gate from before the rule.
func TestEvaluateRefusesAStoredWholeContext(t *testing.T) {
	t.Parallel()

	var facts gate.Facts

	facts.Schema = plannedWithPaths().Version

	p := plannedGate("true", "(if true then context else context).plan.destroy == 0")
	r := gate.Request{
		ID: "r", Principal: "ada", Groups: nil, Action: string(gate.PointChangePlanned),
		Resource: identity.NamespaceObject("acme"), Facts: &facts, Access: nil,
	}

	answers, err := newEngine(t).Evaluate(
		t.Context(), gate.PolicySet{Schema: plannedWithPaths(), Policies: []gate.Policy{p}}, []gate.Request{r},
	)
	if err != nil || len(answers) != 1 {
		t.Fatalf("Evaluate = %v, %v, want one answer", answers, err)
	}

	names := func(d gate.Diagnostic) bool { return d.Policy == p.ID }
	if len(answers[0].Matched) != 0 || !slices.ContainsFunc(answers[0].Diagnostics, names) {
		t.Fatalf("answer = %+v, want a diagnostic of the gate and no match", answers[0])
	}
}

// TestCheckRefusesAnotherNameForAGroup proves that a group cannot be hidden
// behind a record or an if before a field read. The whole group read must have
// the availability guard on its evaluated branch.
func TestCheckRefusesAnotherNameForAGroup(t *testing.T) {
	t.Parallel()

	for name, clause := range map[string]string{
		"record":      `{"c": context.change}.c.inputKeys.contains("cidr")`,
		"if":          `(if true then context.change else context.change).inputKeys.contains("cidr")`,
		"in a branch": `context.source.protected && (if true then context.change else context.change).inputKeys.contains("cidr")`,
		"paths":       `{"p": context.paths}.p.changed.contains("main.tf")`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			diags, err := newEngine(t).Check(t.Context(), plannedWithPaths(),
				[]gate.Policy{plannedGate(clause, "")})
			if err != nil || len(diags) != 1 || !strings.Contains(diags[0].Message, "on the branch that evaluates it") {
				t.Errorf("Check(%s) = %v, %v, want the guard rule", name, diags, err)
			}
		})
	}
}

// TestEvaluateRefusesAStoredUnguardedRead proves that Evaluate does not rely
// on the check at save for a read with a flag in another branch, or one with
// no flag at all. A stored gate of this form is a diagnostic and not a match.
func TestEvaluateRefusesAStoredUnguardedRead(t *testing.T) {
	t.Parallel()

	for name, clause := range map[string]string{
		"flag in the other branch": `context.change.available || !context.change.inputKeys.contains("cidr")`,
		"negative membership":      `!context.change.inputKeys.contains("cidr")`,
		"group alias":              `{"c": context.change}.c.inputKeys.contains("cidr")`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var facts gate.Facts

			facts.Schema = plannedWithPaths().Version

			p := plannedGate(clause, "")
			r := gate.Request{
				ID: "r", Principal: "ada", Groups: nil, Action: string(gate.PointChangePlanned),
				Resource: identity.NamespaceObject("acme"), Facts: &facts, Access: nil,
			}

			answers, err := newEngine(t).Evaluate(
				t.Context(), gate.PolicySet{Schema: plannedWithPaths(), Policies: []gate.Policy{p}},
				[]gate.Request{r},
			)
			if err != nil || len(answers) != 1 {
				t.Fatalf("Evaluate = %v, %v, want one answer", answers, err)
			}

			names := func(d gate.Diagnostic) bool { return d.Policy == p.ID }
			if len(answers[0].Matched) != 0 || !slices.ContainsFunc(answers[0].Diagnostics, names) {
				t.Fatalf("answer = %+v, want a diagnostic of the gate and no match", answers[0])
			}
		})
	}
}

func plannedWithPaths() gate.Schema {
	return gate.Schema{
		Version:  gate.SchemaVersion{Subject: string(gate.PointChangePlanned), Major: 1, Minor: 1},
		PathSets: []gate.ID{"network"},
	}
}

func plannedGate(condition, unless string) gate.Policy {
	return gate.Policy{
		ID: gate.PolicyID{Scope: gate.NamespaceScope("acme"), ID: "whole"}, Version: 1, Kind: gate.PolicyGate,
		Point: gate.PointChangePlanned, Condition: condition, Unless: unless, Text: "",
	}
}
