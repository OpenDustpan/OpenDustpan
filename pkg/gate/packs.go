package gate

import (
	"context"
	"fmt"
	"iter"
	"slices"
	"strconv"

	"opendustpan.org/opendustpan/pkg/identity"
)

// RunTestFile checks a gate against the facts and expected matches of an
// offline test file. It checks matches before mode takes effect. It never
// saves the gate or a decision.
func RunTestFile(ctx context.Context, engine Engine, rule Gate, cases iter.Seq2[Facts, bool]) error {
	if cases == nil || engine == nil {
		return fmt.Errorf("%w: missing test cases or engine", ErrInvalid)
	}
	if err := validateGate(rule); err != nil {
		return err
	}
	rule.Scope = NamespaceScope("example")
	rule.Version = 1
	resource, err := identity.UnitObject("pulumi", "example", "web/prod")
	if err != nil {
		return fmt.Errorf("test resource: %w", err)
	}
	next, stop := iter.Pull2(cases)
	defer stop()
	facts, match, ok := next()
	if !ok {
		return fmt.Errorf("%w: missing test cases", ErrInvalid)
	}
	policies := PolicySet{Schema: Schema{Version: facts.Schema, PathSets: nil}, Policies: []Policy{gatePolicy(&rule)}}
	if checkErr := checkTestGate(ctx, engine, policies); checkErr != nil {
		return checkErr
	}
	for count := 0; ok; count++ {
		if facts.Schema != policies.Schema.Version || facts.Schema.Subject != string(rule.DecisionPoint) {
			return fmt.Errorf("%w: wrong schema in case %d", ErrInvalid, count)
		}
		document := facts
		req := Request{
			ID:        strconv.Itoa(count),
			Principal: "author",
			Groups:    nil,
			Action:    string(rule.DecisionPoint),
			Resource:  resource,
			Facts:     &document,
			Access:    nil,
		}
		var want []PolicyID
		if match {
			want = []PolicyID{rule.PolicyID()}
		}
		if evalErr := checkTestMatch(ctx, engine, policies, req, want); evalErr != nil {
			return evalErr
		}
		facts, match, ok = next()
	}
	return nil
}

func checkTestGate(ctx context.Context, engine Engine, policies PolicySet) error {
	diagnostics, err := engine.Check(ctx, policies.Schema, policies.Policies)
	if err != nil {
		return fmt.Errorf("check test gate: %w", err)
	}
	if len(diagnostics) != 0 {
		return fmt.Errorf("%w: test gate failed the schema check", ErrInvalid)
	}
	return nil
}

func checkTestMatch(ctx context.Context, engine Engine, policies PolicySet, req Request, want []PolicyID) error {
	answers, err := engine.Evaluate(ctx, policies, []Request{req})
	if err != nil {
		return fmt.Errorf("evaluate case %s: %w", req.ID, err)
	}
	if len(answers) != 1 || answers[0].RequestID != req.ID || len(answers[0].Diagnostics) != 0 ||
		!slices.Equal(answers[0].Matched, want) {
		return fmt.Errorf("%w: unexpected result for case %s", ErrInvalid, req.ID)
	}
	return nil
}
