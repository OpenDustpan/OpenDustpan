package gate_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
)

// aliasOfContext reads the plan or the state and hides that from the check of the flag.
// A store can hold it from before the server refused it.
const aliasOfContext = "(if true then context else context).%s == 0"

// TestStoredGateWithTheWholeContextFails proves that a gate that the server refuses
// since a later version does not disappear: the evaluation gives an error that names the
// gate, and the setting onError of the gate decides.
func TestStoredGateWithTheWholeContextFails(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		set     func(swGate) swGate
		wantErr error
		skipped bool
	}{
		"onError fail": {set: func(g swGate) swGate { return g }, wantErr: gate.ErrRuleFailed, skipped: false},
		"onError skip": {set: swGate.skippingErrors, wantErr: nil, skipped: true},
		"evaluate":     {set: swGate.inEvaluate, wantErr: nil, skipped: false},
	} {
		t.Run("change.planned "+name, func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnv(t, nil, changeProducer(), failingProducer(gate.GroupPlan))
			e.putPlannedGate(t, tc.set(newSWGate(
				atUnit, "old", strings.ReplaceAll(aliasOfContext, "%s", "plan.destroy"), gate.OutcomeDeny, "x",
			)))

			_, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))
			wantGateInError(t, err, tc.wantErr, e.onlyRecord(t), tc.skipped)
		})

		t.Run("state.write "+name, func(t *testing.T) {
			t.Parallel()

			e := newSWEnv(t, swUnitsOfTests(), nil)
			e.putGate(t, tc.set(newSWGate(
				atUnit, "old", strings.ReplaceAll(aliasOfContext, "%s", "state.resources"), gate.OutcomeDeny, "x",
			)))

			sc := &gate.StateChange{Current: "sv-current", Resources: 0, Removed: nil, Unavailable: "state read failed"}
			_, err := e.svc.GuardStateWrite(t.Context(), rollbackWrite(t, sc))
			wantGateInError(t, err, tc.wantErr, e.newestRecord(t), tc.skipped)
		})
	}
}

// wantGateInError checks the error of an evaluation and the only gate of its record.
func wantGateInError(t *testing.T, err, want error, rec gate.Record, skipped bool) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}

	if len(rec.Units) != 1 || len(rec.Units[0].Gates) != 1 {
		t.Fatalf("record = %+v, want one gate", rec)
	}

	pr := rec.Units[0].Gates[0]
	if !pr.Error || pr.Matched || pr.Skipped != skipped || !strings.Contains(pr.Diagnostic, "directly after context") {
		t.Fatalf("gate = %+v, want an error that names the rule, skipped = %v", pr, skipped)
	}
}
