package gate

// changePlanV1 flags a plan that is unavailable for review. It names no
// approvers. The pack has no approval rule.
func changePlanV1() StarterPack {
	var rule Gate
	rule.ID = "require-plan"
	rule.DecisionPoint = PointChangePlanned
	rule.Condition = "!context.plan.available"
	rule.Outcome = OutcomeDeny
	rule.Message = "No plan is available for review"
	rule.Mode = ModeEvaluate
	rule.OnError = OnErrorFail

	var missing Facts
	missing.Schema = SchemaVersion{Subject: string(rule.DecisionPoint), Major: 1, Minor: 0}
	missing.Operation.Kind = OperationApply
	present := missing
	present.Plan.Available = true

	return StarterPack{
		ID: "change-plan", Version: 1, Framework: "designed against SOC 2 CC8.1",
		File: TestFile{Gate: rule, Cases: []TestCase{
			{Facts: missing, Match: true},
			{Facts: present, Match: false},
		}},
	}
}
