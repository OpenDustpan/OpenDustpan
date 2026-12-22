package gate_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// newUnansweredEnv returns an environment whose engine gives evaluate for each
// evaluation and check for each check of a gate.
func newUnansweredEnv(t *testing.T, evaluate, check error) bgEnv {
	t.Helper()

	now := bgNow()
	passes := newBGPasses()
	e := newBreakGlassSWEnv(t, swSetup{
		units: swUnits{collections: nil, labels: nil}, engineErr: evaluate, checkErr: check, wrap: nil,
		kinds: fixedKind("production"), producers: nil,
		breakGlass: func(st *sqlite.Store) gate.BreakGlassStore {
			passes.inner = st

			return passes
		},
		now: func() time.Time { return now },
	})
	last := gate.NewPassID()

	return bgEnv{swEnv: e, store: passes, clock: &now, last: &last}
}

// TestBreakGlassPassesUnansweredGates sends a write with a pass while the
// engine does not answer. Only a pass for unanswered gates lets it through, and
// never past a gate that has an answer, a requirement, a final gate of the
// installation or an answer that is not trusted.
func TestBreakGlassPassesUnansweredGates(t *testing.T) {
	t.Parallel()

	deny := newSWGate(atNamespace, "deny", "", gate.OutcomeDeny, "no")
	late := newSWGate(atNamespace, "late", "", gate.OutcomeDeny, "no")
	noAnswerLate := lateCheckError{gate: "late", err: gate.ErrNoAnswer}
	plain := func(p gate.BreakGlassPass) gate.BreakGlassPass { return p }
	unanswered := gate.BreakGlassPass.WithUnansweredGates

	cases := []struct {
		name            string
		gates           []swGate
		evaluate, check error
		pass            func(gate.BreakGlassPass) gate.BreakGlassPass
		want            error
	}{
		{"a pass for unanswered gates", []swGate{deny}, gate.ErrNoAnswer, nil, unanswered, nil},
		{"a pass for a gate in error", []swGate{deny}, gate.ErrNoAnswer, nil, plain, gate.ErrPassRefused},
		{"an answer that is not trusted", []swGate{deny}, gate.ErrUnavailable, nil, unanswered, gate.ErrUnavailable},
		{
			"a final gate of the installation",
			[]swGate{finalGate(atInstall, true)},
			gate.ErrNoAnswer, nil, unanswered,
			gate.ErrPassRefused,
		},
		{"another gate denies", []swGate{late, deny}, nil, noAnswerLate, unanswered, gate.ErrDenied},
		{"one gate has no answer", []swGate{late}, nil, noAnswerLate, unanswered, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newUnansweredEnv(t, tc.evaluate, tc.check)
			for _, g := range tc.gates {
				e.putGate(t, g)
			}

			p := tc.pass(bgPass(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"), bgNow()))
			if err := e.store.IssueBreakGlassPass(t.Context(), p, e.fence, bgIssueEntry()); err != nil {
				t.Fatal(err)
			}

			*e.last = p.ID()

			_, err := e.svc.Evaluate(t.Context(), e.change(t))
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("Evaluate = %v, want %v", err, tc.want)
			}

			if tc.want != nil {
				checkUnused(t, e.store, 1)

				return
			}

			checkUnused(t, e.store, 0)
			rec := e.newestRecord(t)
			checkUnansweredRecord(t, rec, p.ID())
			checkUseEntry(t, e, map[string]string{
				"pass.id": p.ID(), "gates.unanswered": rec.UnansweredGates()[0].Policy.String(),
			})
		})
	}
}

// checkUnansweredRecord checks that rec names the pass and each gate that
// nobody evaluated.
func checkUnansweredRecord(t *testing.T, rec gate.Record, pass string) {
	t.Helper()

	gates := rec.UnansweredGates()
	if rec.Result != gate.ResultWarn || rec.BreakGlass != pass || len(gates) != 1 || gates[0].BrokenBy != pass {
		t.Fatalf("record = %+v, want one unanswered gate that the pass %s broke", rec, pass)
	}

	if !strings.Contains(strings.Join(rec.Warnings, "\n"), "nobody evaluated these gates: "+gates[0].Policy.String()) {
		t.Errorf("warnings = %q, want the name of the unanswered gate", rec.Warnings)
	}
}

// TestBreakGlassRefusedPassKeepsItsMarkWithNoRecord checks that a refusal names
// the pass also when the store refuses the decision record, here for a stale
// fence. A write with no pass has no such mark.
func TestBreakGlassRefusedPassKeepsItsMarkWithNoRecord(t *testing.T) {
	t.Parallel()

	for _, pass := range []string{"", gate.NewPassID()} {
		e := newBGEnv(t)
		e.putGate(t, newSWGate(atUnit, "broken", bgBroken, gate.OutcomeDeny, "x"))

		c := e.change(t)
		c.BreakGlass = pass
		c.Fence.FailoverVersion++

		_, err := e.svc.Evaluate(t.Context(), c)
		if !errors.Is(err, namespace.ErrFenced) || errors.Is(err, gate.ErrPassRefused) != (pass != "") {
			t.Errorf("Evaluate(pass %q) = %v, want the error of the record and the mark only for a pass", pass, err)
		}

		if n := len(e.records(t)); n != 0 {
			t.Errorf("Evaluate(pass %q) stored %d records, want none", pass, n)
		}
	}
}
