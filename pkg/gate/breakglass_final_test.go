package gate_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// finalGate returns a gate of the scope at that gives an error.
func finalGate(at string, final bool) swGate {
	g := newSWGate(at, "broken", bgBroken, gate.OutcomeDeny, "x")
	g.final = final

	return g
}

// checkFinalRefusal checks that err is the refusal of the gate in error, and
// that it names the action that the person lacks.
func checkFinalRefusal(t *testing.T, err error) {
	t.Helper()

	var refusal *gate.RefusalError
	if !errors.As(err, &refusal) || !errors.Is(err, gate.ErrRuleFailed) ||
		!slices.ContainsFunc(refusal.Messages, func(m string) bool {
			return strings.Contains(m, string(identity.ActionInstallationBreakGateError))
		}) {
		t.Errorf("refusal = %v, want gate.ErrRuleFailed that names the missing action", err)
	}
}

// checkUnused checks that the store holds want passes that no write used. A
// refused use keeps the pass.
func checkUnused(t *testing.T, passes *bgPasses, want int) {
	t.Helper()

	if got := passes.unused(); got != want {
		t.Errorf("unused passes = %d, want %d", got, want)
	}
}

// TestBreakGlassFinalGateNeedsItsOwnPass sends a pass straight to the service,
// as if the issue had not checked the final gates of the installation. Only a
// pass for final gates lets the write through one. Each other gate in error
// takes both kinds of pass.
func TestBreakGlassFinalGateNeedsItsOwnPass(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		gate   swGate
		final  bool
		pass   bool
		unused int
	}{
		{"a final gate of the installation and a plain pass", finalGate(atInstall, true), false, false, 1},
		{"a final gate of the installation and a pass for it", finalGate(atInstall, true), true, true, 0},
		{"a gate of the installation that is not final", finalGate(atInstall, false), false, true, 0},
		{"a final gate of the namespace", finalGate(atNamespace, true), false, true, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newBGEnv(t)
			e.putGate(t, tc.gate)

			p := bgPass(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"), bgNow())
			if tc.final {
				p = p.WithFinalGates()
			}

			if err := e.store.IssueBreakGlassPass(t.Context(), p, e.fence, bgIssueEntry()); err != nil {
				t.Fatal(err)
			}

			*e.last = p.ID()

			_, err := e.svc.Evaluate(t.Context(), e.change(t))
			if (err == nil) != tc.pass {
				t.Fatalf("Evaluate = %v, want passed %v", err, tc.pass)
			}

			if !tc.pass {
				checkFinalRefusal(t, err)
			}

			checkUnused(t, e.store, tc.unused)
		})
	}
}

// idUnits gives each unit the stable ID id.
type idUnits struct{ id string }

func (u idUnits) Unit(context.Context, identity.Object) (gate.UnitInfo, error) {
	return gate.UnitInfo{ID: u.id, Collection: "", Labels: []string{}}, nil
}

// newIDEnv returns an environment whose source gives each unit the stable ID
// id, and its pass store.
func newIDEnv(t *testing.T, id string) (swEnv, *bgPasses) {
	t.Helper()

	passes := newBGPasses(nil)
	e := newBreakGlassSWEnv(t, swSetup{
		units: idUnits{
			id: id,
		},
		engineErr: nil,
		checkErr:  nil,
		wrap:      nil,
		kinds:     fixedKind("production"),
		producers: nil,
		breakGlass: func(st *sqlite.Store) gate.BreakGlassStore {
			passes.inner = st

			return passes
		},
		now: bgNow,
	})

	return e, passes
}

// TestBreakGlassUsesTheStableIDOfTheSource checks the stable ID of the unit in
// the record and in the key of a pass. A route names a unit by its name, so the
// ID comes from the source of the unit facts. A source that gives another unit
// than the reference names fails closed.
func TestBreakGlassUsesTheStableIDOfTheSource(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		source    string
		reference string
		kind      error
		unused    int
	}{
		{"the ID of the source", "ws-test-web", "", nil, 0},
		{"the same ID in both", "ws-test-web", "ws-test-web", nil, 0},
		{"a new unit with the name of the old one", "ws-new-web", "", gate.ErrRuleFailed, 1},
		{"a source that gives another unit", "ws-other", "ws-test-web", gate.ErrUnavailable, 1},
		{"no ID at all", "", "", gate.ErrInvalid, 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e, passes := newIDEnv(t, tc.source)
			e.putGate(t, finalGate(atNamespace, false))

			p := bgPass(t, "prn-alice", gate.OperationApply, bgUnit(t, "web", "ws-test-web"), bgNow())
			if err := passes.IssueBreakGlassPass(t.Context(), p, e.fence, bgIssueEntry()); err != nil {
				t.Fatal(err)
			}

			c := swChange(t, e.fence)
			c.Subject.PrincipalID, c.Operation, c.BreakGlass = "prn-alice", gate.OperationApply, p.ID()
			c.Units = []identity.Object{bgUnit(t, "web", "x").WithUnitID(tc.reference)}

			_, err := e.svc.Evaluate(t.Context(), c)
			if !errors.Is(err, tc.kind) {
				t.Fatalf("Evaluate = %v, want %v", err, tc.kind)
			}

			checkUnused(t, passes, tc.unused)

			if tc.kind != nil {
				return
			}

			rec := e.newestRecord(t)
			if rec.SubjectID != "prn-alice" || rec.Units[0].UnitID != "ws-test-web" {
				t.Errorf("record names %q and %q, want the stable IDs", rec.SubjectID, rec.Units[0].UnitID)
			}
		})
	}
}
