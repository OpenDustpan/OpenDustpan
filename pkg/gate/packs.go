package gate

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"opendustpan.org/opendustpan/pkg/identity"
)

// StarterPack holds one gate and its offline tests. The gate has no stored scope.
type StarterPack struct {
	ID        string
	Version   int
	Framework string
	File      TestFile
}

// TestFile pairs a gate with its expected matches.
type TestFile struct {
	Gate  Gate
	Cases []TestCase
}

// TestCase describes one evaluation of the gate condition.
type TestCase struct {
	Facts Facts
	Match bool
}

// StarterPacks returns fresh copies of the shipped data. No store is involved.
func StarterPacks() ([]StarterPack, error) {
	p := changePlanV1()
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return []StarterPack{p}, nil
}

// Validate accepts only the shipped wording and evaluate mode. An exact
// comparison also excludes extra claims after the framework name.
func (p *StarterPack) Validate() error {
	g := &p.File.Gate
	if p.ID != "change-plan" || p.Version != 1 || p.Framework != "designed against SOC 2 CC8.1" ||
		g.Message != "No plan is available for review" || g.Mode != ModeEvaluate || len(p.File.Cases) == 0 {
		return fmt.Errorf("%w: invalid starter pack", ErrInvalid)
	}
	return validateStarterGate(g)
}

func validateStarterGate(g *Gate) error {
	if g.ID != "require-plan" || g.DecisionPoint != PointChangePlanned || g.Condition != "!context.plan.available" ||
		g.Unless != "" ||
		g.Outcome != OutcomeDeny ||
		g.OnError != OnErrorFail ||
		g.Final {
		return fmt.Errorf("%w: unexpected starter gate", ErrInvalid)
	}
	return validateGate(*g)
}

// RunTestFile checks a gate with the supplied engine and compares the
// matches before mode takes effect. It never saves the gate or a decision.
func RunTestFile(ctx context.Context, engine Engine, file TestFile) error {
	if len(file.Cases) == 0 || engine == nil {
		return fmt.Errorf("%w: missing test cases or engine", ErrInvalid)
	}
	rule := file.Gate
	if err := validateGate(rule); err != nil {
		return err
	}
	rule.Scope = NamespaceScope("example")
	rule.Version = 1
	schema := Schema{Version: file.Cases[0].Facts.Schema, PathSets: nil}
	policies := []Policy{gatePolicy(&rule)}
	diagnostics, err := engine.Check(ctx, schema, policies)
	if err != nil {
		return fmt.Errorf("check test gate: %w", err)
	}
	if len(diagnostics) != 0 {
		return fmt.Errorf("%w: test gate failed the schema check", ErrInvalid)
	}
	return file.checkCases(ctx, engine, PolicySet{Schema: schema, Policies: policies})
}

func (f *TestFile) checkCases(ctx context.Context, engine Engine, policies PolicySet) error {
	resource, err := identity.UnitObject("pulumi", "example", "web/prod")
	if err != nil {
		return fmt.Errorf("test resource: %w", err)
	}
	for i := range f.Cases {
		c := &f.Cases[i]
		if c.Facts.Schema != policies.Schema.Version || c.Facts.Schema.Subject != string(f.Gate.DecisionPoint) {
			return fmt.Errorf("%w: wrong schema in case %d", ErrInvalid, i)
		}
		req := Request{
			ID:        strconv.Itoa(i),
			Principal: "author",
			Groups:    nil,
			Action:    string(f.Gate.DecisionPoint),
			Resource:  resource,
			Facts:     &c.Facts,
			Access:    nil,
		}
		answers, evalErr := engine.Evaluate(ctx, policies, []Request{req})
		if evalErr != nil {
			return fmt.Errorf("evaluate case %d: %w", i, evalErr)
		}
		var want []PolicyID
		if c.Match {
			want = []PolicyID{policies.Policies[0].ID}
		}
		if len(answers) != 1 || answers[0].RequestID != req.ID || len(answers[0].Diagnostics) != 0 ||
			!slices.Equal(answers[0].Matched, want) {
			return fmt.Errorf("%w: unexpected result for case %d", ErrInvalid, i)
		}
	}
	return nil
}
