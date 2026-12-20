// Package gatepack holds the starter gates and their offline cases.
package gatepack

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/gate"
)

// Pack holds one gate and its offline tests. The gate has no stored scope.
type Pack struct {
	ID        string
	Version   int
	Framework string
	File      testFile
}

// testFile pairs a gate with its expected matches.
type testFile struct {
	Gate  gate.Gate
	Cases []testCase
}

// testCase describes one evaluation of the gate condition.
type testCase struct {
	Facts gate.Facts
	Match bool
}

// List returns fresh copies of the shipped data. No store is involved.
func List() ([]Pack, error) {
	p := changePlanV1()
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return []Pack{p}, nil
}

// Validate accepts only the shipped wording and evaluate mode. An exact
// comparison also excludes extra claims after the framework name.
func (p *Pack) Validate() error {
	g := &p.File.Gate
	if p.ID != "change-plan" || p.Version != 1 || p.Framework != "designed against SOC 2 CC8.1" ||
		g.Message != "No plan is available for review" || g.Mode != gate.ModeEvaluate || len(p.File.Cases) == 0 {
		return fmt.Errorf("%w: invalid starter pack", gate.ErrInvalid)
	}
	return validateStarterGate(g)
}

func validateStarterGate(g *gate.Gate) error {
	if g.ID != "require-plan" || g.DecisionPoint != gate.PointChangePlanned ||
		g.Condition != "!context.plan.available" ||
		g.Unless != "" ||
		g.Outcome != gate.OutcomeDeny ||
		g.OnError != gate.OnErrorFail ||
		g.Final {
		return fmt.Errorf("%w: unexpected starter gate", gate.ErrInvalid)
	}
	return nil
}

// All yields each fact document and the match that the gate must give.
func (f *testFile) All(yield func(gate.Facts, bool) bool) {
	for i := range f.Cases {
		c := &f.Cases[i]
		if !yield(c.Facts, c.Match) {
			return
		}
	}
}
