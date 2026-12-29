package gate_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
)

const (
	onlyKnownDestroy   = "context.plan.available && context.plan.destroy > 0"
	onlyUnknown        = "!context.plan.available"
	unknownOrDestroy   = "!context.plan.available || context.plan.destroy > 0"
	notePlanNotChecked = "The gate did not check the plan, because the server does not know these facts."
)

// TestChangePlannedNamesTheGateThatCouldNotCheck proves for the three forms of a count
// gate that the record names the gate which did not check an unknown
// plan, and that a known plan gives no such note.
func TestChangePlannedNamesTheGateThatCouldNotCheck(t *testing.T) {
	t.Parallel()

	known := fakeProducer{group: gate.GroupPlan, fill: func(_ gate.Change, _ int, f *gate.Facts) error {
		f.Plan.Available, f.Plan.Destroy = true, 1

		return nil
	}}

	for name, tc := range map[string]struct {
		condition string
		producers []gate.Producer
		want      gate.Result
		note      string
	}{
		"only known, known plan":     {onlyKnownDestroy, []gate.Producer{changeProducer(), known}, gate.ResultDeny, ""},
		"only unknown, known plan":   {onlyUnknown, []gate.Producer{changeProducer(), known}, gate.ResultAllow, ""},
		"unknown or, known plan":     {unknownOrDestroy, []gate.Producer{changeProducer(), known}, gate.ResultDeny, ""},
		"only known, unknown plan":   {onlyKnownDestroy, []gate.Producer{changeProducer()}, gate.ResultAllow, notePlanNotChecked},
		"only unknown, unknown plan": {onlyUnknown, []gate.Producer{changeProducer()}, gate.ResultDeny, ""},
		"unknown or, unknown plan":   {unknownOrDestroy, []gate.Producer{changeProducer()}, gate.ResultDeny, ""},
		"other facts, unknown plan":  {`context.source.kind == "schedule"`, []gate.Producer{changeProducer()}, gate.ResultAllow, ""},
		"stopped by another fact": {
			`context.source.kind == "schedule" && (` + unknownOrDestroy + ")",
			[]gate.Producer{changeProducer()},
			gate.ResultAllow, "",
		},
		"plan and an unknown cost": {
			onlyKnownDestroy + " && context.cost.available",
			[]gate.Producer{changeProducer()},
			gate.ResultAllow,
			"The gate did not check the cost and the plan, because the server does not know these facts.",
		},
		"stopped by a later fact": {
			onlyKnownDestroy + ` && context.source.kind == "schedule"`,
			[]gate.Producer{changeProducer()},
			gate.ResultAllow, "",
		},
		"cost that a schedule stops": {
			`(context.source.kind == "schedule" && context.cost.available) || (` + onlyKnownDestroy + ")",
			[]gate.Producer{changeProducer()},
			gate.ResultAllow, notePlanNotChecked,
		},
		"plan and one of two others": {
			onlyKnownDestroy + " && (context.cost.available || context.budget.available)",
			[]gate.Producer{changeProducer()},
			gate.ResultAllow,
			"The gate did not check the budget and the cost and the plan, because the server does not know these facts.",
		},
		"one of two pairs": {
			"(" + onlyKnownDestroy + " && context.cost.available) || (context.budget.available && context.drift.available)",
			[]gate.Producer{changeProducer()},
			gate.ResultAllow,
			"The gate did not check the budget and the cost and the drift and the plan, " +
				"because the server does not know these facts.",
		},
		"known plan without a match": {"context.plan.available && context.plan.destroy > 1", []gate.Producer{changeProducer(), known}, gate.ResultAllow, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnv(t, nil, tc.producers...)
			e.putPlannedGate(t, newSWGate(atUnit, "g", tc.condition, gate.OutcomeDeny, ""))

			d, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
			rec := e.onlyRecord(t)
			checkPlannedOutcome(t, d, err, rec, tc.want)

			if got := rec.Units[0].Gates[0].Note; got != tc.note {
				t.Errorf("note = %q, want %q", got, tc.note)
			}
		})
	}
}

// TestChangePlannedRefusesAnUncheckedNoteOfAnotherGate has an engine that names a gate
// which was not asked. Nothing in such an answer decides.
func TestChangePlannedRefusesAnUncheckedNoteOfAnotherGate(t *testing.T) {
	t.Parallel()

	var answer gate.Answer

	answer.RequestID = swUnit(t, "web").String()
	answer.Unchecked = map[gate.PolicyID][]gate.Group{
		{Scope: gate.NamespaceScope("acme"), ID: "other"}: {gate.GroupPlan},
	}

	for _, want := range []gate.Result{gate.ResultError, gate.ResultAllow} {
		e := newPlannedEnv(t, answersError{answers: []gate.Answer{answer}}, changeProducer())
		e.putPlannedGate(t, newSWGate(atUnit, "g", onlyKnownDestroy, gate.OutcomeDeny, ""))

		d, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
		checkPlannedOutcome(t, d, err, e.onlyRecord(t), want)

		// The same answer without the other gate is valid.
		answer.Unchecked = nil
	}
}

// countGate returns a gate at change.planned.
func countGate(condition, unless string, outcome gate.Outcome) gate.Gate {
	var g gate.Gate

	g.Scope, g.ID, g.DecisionPoint = gate.NamespaceScope("acme"), "g", gate.PointChangePlanned
	g.Condition, g.Unless, g.Outcome, g.Mode, g.Message = condition, unless, outcome, gate.ModeEnforce, "stop"
	g.OnError = gate.OnErrorFail

	return g
}

func newWarningService(t *testing.T, engine gate.Engine) *gate.ConfigService {
	t.Helper()

	svc, err := gate.NewConfigService(gate.ConfigServiceConfig{
		Store: &recordingStore{Store: nil, writes: nil, rule: nil, def: nil}, Namespaces: fakeNamespaces{},
		Approvers: newIDGroups(), Users: fakeUsers{}, Engine: engine, LimitGroups: allowReach,
		Managers: callerManages{}, Fresh: nil, Now: configNow,
	})
	if err != nil {
		t.Fatalf("NewConfigService() = %v", err)
	}

	return svc
}

// TestAnswerOfAnEngineCannotNoteADecidedGate has an engine that names a gate which
// matched, and one that failed. The record notes only a gate that did not match.
func TestAnswerOfAnEngineCannotNoteADecidedGate(t *testing.T) {
	t.Parallel()

	id := gate.PolicyID{Scope: swUnitScope(t, "web"), ID: "g"}

	for name, tc := range map[string]struct {
		matched []gate.PolicyID
		failed  []gate.Diagnostic
		want    gate.Result
	}{
		"matched": {[]gate.PolicyID{id}, nil, gate.ResultDeny},
		"failed":  {nil, []gate.Diagnostic{{Policy: id, Message: "x"}}, gate.ResultError},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			answer := gate.Answer{
				RequestID: swUnit(
					t,
					"web",
				).String(),
				Matched:          tc.matched,
				Diagnostics:      tc.failed,
				StateIndependent: nil,
				Unchecked:        map[gate.PolicyID][]gate.Group{id: {gate.GroupPlan}},
			}

			e := newPlannedEnv(t, answersError{answers: []gate.Answer{answer}}, changeProducer())
			e.putPlannedGate(t, newSWGate(atUnit, "g", onlyKnownDestroy, gate.OutcomeDeny, ""))

			d, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
			rec := e.onlyRecord(t)
			checkPlannedOutcome(t, d, err, rec, tc.want)

			if got := rec.Units[0].Gates[0].Note; got != "" {
				t.Errorf("note = %q, want none", got)
			}
		})
	}
}

func TestGateWarnings(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		condition, unless string
		outcome           gate.Outcome
		want              string
	}{
		"deny with only a known plan":     {onlyKnownDestroy, "", gate.OutcomeDeny, "context.plan.available"},
		"approval with only a known plan": {onlyKnownDestroy, "", gate.ApprovalOutcome("two-eyes"), "context.plan.available"},
		"unless without the plan":         {"", "!context.plan.available || context.plan.destroy == 0", gate.OutcomeDeny, "context.plan.available"},
		"the safe form":                   {unknownOrDestroy, "", gate.OutcomeDeny, ""},
		"a warn gate":                     {onlyKnownDestroy, "", gate.OutcomeWarn, ""},
		"a match by another fact":         {`context.source.kind == "schedule" || ` + onlyKnownDestroy, "", gate.OutcomeDeny, ""},
		"a path set of known paths": {
			`context.paths.available && context.paths.touches["network"]`, "", gate.OutcomeDeny, "context.paths.available",
		},
		"a path set before the flag": {
			`context.paths.touches["network"] && context.paths.available`, "", gate.OutcomeDeny, "context.paths.available",
		},
		"only a path set, before the flag": {
			`context.paths.only["network"] && context.paths.available`, "", gate.OutcomeDeny, "context.paths.available",
		},
		"the safe form of a path set": {
			`!context.paths.available || context.paths.touches["network"]`, "", gate.OutcomeDeny, "",
		},
		"a condition with no plan": {`context.source.kind == "schedule"`, "", gate.OutcomeDeny, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			svc := newWarningService(t, cedargo.New())

			got, err := svc.GateWarnings(t.Context(), countGate(tc.condition, tc.unless, tc.outcome))
			if err != nil {
				t.Fatal(err)
			}

			if tc.want == "" && len(got) != 0 {
				t.Fatalf("warnings = %q, want none", got)
			}

			if tc.want != "" && (len(got) != 1 || !strings.Contains(got[0], tc.want)) {
				t.Fatalf("warnings = %q, want one that names %s", got, tc.want)
			}
		})
	}
}

// TestGateWarningsChecksItsInput proves that the check does not rely on the save: it
// gives the engine no text and no schema above the limits.
func TestGateWarningsChecksItsInput(t *testing.T) {
	t.Parallel()

	var sets strings.Builder

	sets.WriteString("context.paths.available")

	for i := range gate.MaxPathSetsPerScope + 1 {
		fmt.Fprintf(&sets, ` && context.paths.only["p%d"]`, i)
	}

	for condition, want := range map[string]error{
		sets.String(): gate.ErrLimit,
		"true // " + strings.Repeat("x", gate.MaxConditionBytes): gate.ErrLimit,
	} {
		_, err := newWarningService(
			t,
			cedargo.New(),
		).GateWarnings(t.Context(), countGate(condition, "", gate.OutcomeDeny))
		if !errors.Is(err, want) {
			t.Errorf("GateWarnings(%.40s) = %v, want %v", condition, err, want)
		}
	}
}

func TestGateWarningsWithNoEngine(t *testing.T) {
	t.Parallel()

	_, err := newWarningService(t, nil).GateWarnings(t.Context(), countGate(onlyKnownDestroy, "", gate.OutcomeDeny))
	if !errors.Is(err, gate.ErrUnavailable) {
		t.Fatalf("GateWarnings() = %v, want ErrUnavailable", err)
	}
}
