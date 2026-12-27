package gate_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/gate/cedargo"
)

// TestStoredGateWithTheWholeContextFails proves that a stored gate that the server
// refuses now does not disappear: the evaluation gives an error that names the gate, and
// the setting onError of the gate decides.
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
			e.putPlannedGate(t, tc.set(aliasGate("plan.destroy")))

			_, err := e.svc.Evaluate(t.Context(), e.change(t, "web"))

			if pr := gateInError(t, err, tc.wantErr, e.onlyRecord(t)); pr.Skipped != tc.skipped {
				t.Fatalf("gate = %+v, want skipped = %v", pr, tc.skipped)
			}
		})

		// The gate passed the check of the current engine at its save, as a gate from
		// before the rule did.
		t.Run("state.write "+name, func(t *testing.T) {
			t.Parallel()

			e := newSWEnv(t, swUnitsOfTests(), nil)
			e.putGateOf(t, tc.set(aliasGate("state.resources")), "", cedargo.New().Version())

			sc := &gate.StateChange{Current: "sv-current", Resources: 0, Removed: nil, Unavailable: ""}
			_, err := e.svc.GuardStateWrite(t.Context(), rollbackWrite(t, sc))

			if pr := gateInError(t, err, tc.wantErr, e.newestRecord(t)); pr.Skipped != tc.skipped {
				t.Fatalf("gate = %+v, want skipped = %v", pr, tc.skipped)
			}
		})
	}
}

// TestStoredGateWithTheWholeContextAndNoState has a state that the server cannot read.
// The server cannot say that the gate does not read the state, so it refuses the write,
// also for a gate that skips its own errors.
func TestStoredGateWithTheWholeContextAndNoState(t *testing.T) {
	t.Parallel()

	e := newSWEnv(t, swUnitsOfTests(), nil)
	e.putGateOf(t, aliasGate("state.resources").skippingErrors(), "", cedargo.New().Version())

	sc := &gate.StateChange{Current: "sv-current", Resources: 0, Removed: nil, Unavailable: "state read failed"}
	if _, err := e.svc.GuardStateWrite(t.Context(), rollbackWrite(t, sc)); !errors.Is(err, gate.ErrRuleFailed) {
		t.Fatalf("GuardStateWrite() = %v, want ErrRuleFailed", err)
	}

	if rec := e.newestRecord(t); !rec.Units[0].Gates[0].Error || rec.Units[0].Gates[0].Skipped {
		t.Fatalf("gate = %+v, want an error that is not skipped", rec.Units[0].Gates[0])
	}
}

// aliasGate reads the count under another name for context, which hides from the check of
// the save that it does not read the flag. A store can hold it from before the rule.
func aliasGate(count string) swGate {
	return newSWGate(
		atUnit, "old", "(if true then context else context)."+count+" == 0", gate.OutcomeDeny, "x",
	)
}

// gateInError checks the error of an evaluation and returns the only gate of its record,
// which must have an error that names the rule.
func gateInError(t *testing.T, err, want error, rec gate.Record) gate.PolicyResult {
	t.Helper()

	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}

	if len(rec.Units) != 1 || len(rec.Units[0].Gates) != 1 {
		t.Fatalf("record = %+v, want one gate", rec)
	}

	pr := rec.Units[0].Gates[0]
	if !pr.Error || pr.Matched || !strings.Contains(pr.Diagnostic, "directly after context") {
		t.Fatalf("gate = %+v, want an error that names the rule", pr)
	}

	return pr
}
