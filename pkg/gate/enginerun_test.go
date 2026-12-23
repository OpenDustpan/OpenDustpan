package gate_test

import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
)

// unitErrorsError makes swEngine fail the evaluation of the units that it names, and
// answer for each other unit.
type unitErrorsError map[string]error

func (unitErrorsError) Error() string { return "the engine fails for some units" }

// of returns the error for the first request of a unit that u names.
func (u unitErrorsError) of(reqs []gate.Request) error {
	for i := range reqs {
		for unit, err := range u {
			if strings.HasSuffix(reqs[i].Resource.String(), "/"+unit) {
				return err
			}
		}
	}

	return nil
}

// TestChangePlannedNoAnswerForOneUnit has an engine that gives no answer about
// the unit other, and a gate of the namespace with onError skip. What the engine
// says about the unit web still decides, in each order of the units.
func TestChangePlannedNoAnswerForOneUnit(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		outcome gate.Outcome
		web     error
		onError gate.OnError
		wantErr error
		want    gate.Result
	}{
		"deny": {
			outcome: gate.OutcomeDeny, web: nil, onError: gate.OnErrorSkip,
			wantErr: gate.ErrDenied, want: gate.ResultDeny,
		},
		"approval": {
			outcome: gate.ApprovalOutcome("two-eyes"), web: nil, onError: gate.OnErrorSkip,
			wantErr: nil, want: gate.ResultAwaitingApproval,
		},
		"warning": {
			outcome: gate.OutcomeWarn, web: nil, onError: gate.OnErrorSkip,
			wantErr: nil, want: gate.ResultWarn,
		},
		"bad answer": {
			outcome: gate.OutcomeDeny, web: badAnswer(), onError: gate.OnErrorSkip,
			wantErr: gate.ErrUnavailable, want: gate.ResultError,
		},
		"warning, and the gate does not skip": {
			outcome: gate.OutcomeWarn, web: nil, onError: gate.OnErrorFail,
			wantErr: gate.ErrUnavailable, want: gate.ResultError,
		},
	} {
		for _, units := range [][]string{{"web", "other"}, {"other", "web"}} {
			t.Run(name+", "+units[0]+" first", func(t *testing.T) {
				t.Parallel()

				fails := unitErrorsError{"other": noAnswer()}
				if tc.web != nil {
					fails["web"] = tc.web
				}

				e := newPlannedEnv(t, fails, changeProducer(), planProducer(1))
				e.putRule(t, atNamespace, 1, "bob")

				g := newSWGate(atNamespace, "g", destroys, tc.outcome, "")
				g.onError = tc.onError
				e.putPlannedGate(t, g)

				_, err := e.svc.Evaluate(t.Context(), e.change(t, units...))
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Evaluate() = %v, want %v", err, tc.wantErr)
				}

				rec := e.onlyRecord(t)
				if rec.Result != tc.want {
					t.Fatalf("result = %s, want %s", rec.Result, tc.want)
				}

				checkOneAnswer(t, rec, tc.web == nil)
			})
		}
	}
}

// checkOneAnswer checks that the record shows a match for the unit web when the
// engine answered about it, and an error for the unit other.
func checkOneAnswer(t *testing.T, rec gate.Record, webAnswered bool) {
	t.Helper()

	for i := range rec.Units {
		pr := &rec.Units[i].Gates[0]
		answered := webAnswered && strings.HasSuffix(rec.Units[i].Unit.String(), "/web")

		if pr.Matched != answered || pr.Error == answered {
			t.Errorf("unit %s = %+v, want a match %v", rec.Units[i].Unit, pr, answered)
		}
	}
}

// TestNoAnswerToOneCheckKeepsTheOtherGates has an engine that gives no answer to
// the check of the gate a, which is in evaluate mode. The gate b denies, although
// it skips an engine with no answer: the engine did answer about it.
func TestNoAnswerToOneCheckKeepsTheOtherGates(t *testing.T) {
	t.Parallel()

	t.Run("change.planned", func(t *testing.T) {
		t.Parallel()

		e := newPlannedEnvWith(
			t, plannedUnits(t), nil, lateCheckError{gate: "a", err: noAnswer()}, changeProducer(), planProducer(1),
		)
		e.putPlannedGate(t, newSWGate(atUnit, "a", destroys, gate.OutcomeDeny, "").inEvaluate())
		e.putPlannedGate(t, newSWGate(atUnit, "b", destroys, gate.OutcomeDeny, "").skippingErrors())

		if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); !errors.Is(err, gate.ErrDenied) {
			t.Fatalf("Evaluate() = %v, want ErrDenied", err)
		}

		checkOnlyFirstInError(t, e.onlyRecord(t).Units[0].Gates)
	})

	t.Run("state.write", func(t *testing.T) {
		t.Parallel()

		// The gates of this store were last checked with another engine
		// version, so the service checks each one again.
		e := newBreakGlassSWEnv(t, swSetup{
			log: slog.New(slog.DiscardHandler),
			units: swUnits{
				collections: nil,
				labels:      nil,
			},
			engineErr:  nil,
			checkErr:   lateCheckError{gate: "a", err: noAnswer()},
			wrap:       nil,
			kinds:      fixedKind("production"),
			producers:  nil,
			breakGlass: nil,
			now:        nil,
		})
		e.putGate(t, newSWGate(atUnit, "a", "", gate.OutcomeDeny, "x").inEvaluate())
		e.putGate(t, newSWGate(atUnit, "b", "", gate.OutcomeDeny, "x").skippingErrors())

		_, err := e.svc.GuardStateWrite(t.Context(), swWrite(t, "alice", "web", gate.OperationLock))
		if !errors.Is(err, gate.ErrDenied) {
			t.Fatalf("GuardStateWrite() = %v, want ErrDenied", err)
		}

		checkOnlyFirstInError(t, e.newestRecord(t).Units[0].Gates)
	})
}

func checkOnlyFirstInError(t *testing.T, gates []gate.PolicyResult) {
	t.Helper()

	if len(gates) != 2 || !gates[0].Error || gates[0].Matched || gates[1].Error || !gates[1].Matched {
		t.Fatalf("gates = %+v, want the gate a in error and a match of the gate b", gates)
	}
}

// TestNoAnswerOutsideTheScopeOfAGate has a gate of the unit web that does not
// skip, and an engine with no answer about the unit other. The engine decided on
// that gate, so the change goes on.
func TestNoAnswerOutsideTheScopeOfAGate(t *testing.T) {
	t.Parallel()

	e := newPlannedEnv(t, unitErrorsError{"other": noAnswer()}, changeProducer(), planProducer(1))
	e.putPlannedGate(t, newSWGate(atUnit, "a", destroys, gate.OutcomeWarn, ""))
	e.putPlannedGate(t, newSWGate(atOtherUnit, "b", destroys, gate.OutcomeDeny, "").skippingErrors())

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web", "other")); err != nil {
		t.Fatalf("Evaluate() = %v, want nil", err)
	}

	if rec := e.onlyRecord(t); rec.Result != gate.ResultWarn || !rec.Units[1].Gates[0].Skipped {
		t.Fatalf("record = %+v, want a warning, and the gate b skipped", rec)
	}
}

// TestBadAnswerAboutAnotherGateStops has a bad answer to the check of a gate in
// evaluate mode. An engine that gives one is not trusted for the enforced gate
// beside it either.
func TestBadAnswerAboutAnotherGateStops(t *testing.T) {
	t.Parallel()

	e := newPlannedEnvWith(
		t, plannedUnits(t), nil, lateCheckError{gate: "a", err: badAnswer()}, changeProducer(), planProducer(1),
	)
	e.putPlannedGate(t, newSWGate(atUnit, "a", destroys, gate.OutcomeDeny, "").inEvaluate())
	e.putPlannedGate(t, newSWGate(atUnit, "b", destroys, gate.OutcomeWarn, "").skippingErrors())

	if _, err := e.svc.Evaluate(t.Context(), e.change(t, "web")); !errors.Is(err, gate.ErrUnavailable) {
		t.Fatalf("Evaluate() = %v, want ErrUnavailable", err)
	}

	if rec := e.onlyRecord(t); rec.Result != gate.ResultError {
		t.Errorf("result of the record = %s, want %s", rec.Result, gate.ResultError)
	}
}

// TestBadAnswerAboutAnotherUnitStops has a bad answer about the unit other,
// which has only a gate in evaluate mode. An engine that gives one is not
// trusted for the enforced gate of the unit web either, in each order.
func TestBadAnswerAboutAnotherUnitStops(t *testing.T) {
	t.Parallel()

	for _, units := range [][]string{{"web", "other"}, {"other", "web"}} {
		t.Run(units[0]+" first", func(t *testing.T) {
			t.Parallel()

			e := newPlannedEnv(t, unitErrorsError{"other": badAnswer()}, changeProducer(), planProducer(1))
			e.putPlannedGate(t, newSWGate(atOtherUnit, "a", destroys, gate.OutcomeDeny, "").inEvaluate())
			e.putPlannedGate(t, newSWGate(atUnit, "b", destroys, gate.OutcomeWarn, "").skippingErrors())

			if _, err := e.svc.Evaluate(t.Context(), e.change(t, units...)); !errors.Is(err, gate.ErrUnavailable) {
				t.Fatalf("Evaluate() = %v, want ErrUnavailable", err)
			}

			if rec := e.onlyRecord(t); rec.Result != gate.ResultError {
				t.Errorf("result of the record = %s, want %s", rec.Result, gate.ResultError)
			}
		})
	}
}
