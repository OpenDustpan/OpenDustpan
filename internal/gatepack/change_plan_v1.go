package gatepack

import "opendustpan.org/opendustpan/pkg/gate"

// changePlanV1 flags a plan that is unavailable for review. It names no
// approvers. The pack has no approval rule.
func changePlanV1() Pack {
	var rule gate.Gate
	rule.ID = "require-plan"
	rule.DecisionPoint = gate.PointChangePlanned
	rule.Condition = "!context.plan.available"
	rule.Outcome = gate.OutcomeDeny
	rule.Message = "No plan is available for review"
	rule.Mode = gate.ModeEvaluate
	rule.OnError = gate.OnErrorFail

	var missing gate.Facts
	missing.Schema = gate.SchemaVersion{Subject: string(rule.DecisionPoint), Major: 1, Minor: 1}
	missing.Operation.Kind = gate.OperationApply
	present := missing
	present.Plan.Available = true

	return Pack{
		ID: "change-plan", Version: 1, Framework: "designed against SOC 2 CC8.1",
		File: testFile{Gate: rule, Cases: []testCase{
			{Facts: missing, Match: true},
			{Facts: present, Match: false},
		}},
	}
}
