package gate

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// spyBreakGlassStore counts its Use calls and returns no pass.
type spyBreakGlassStore struct {
	uses int
}

func (*spyBreakGlassStore) IssueBreakGlassPass(context.Context, BreakGlassPass, namespace.Fence, audit.Entry) error {
	return nil
}

func (s *spyBreakGlassStore) UseBreakGlassPass(
	context.Context, BreakGlassKey, Record, namespace.Fence, func(BreakGlassPass) error,
) (BreakGlassPass, error) {
	s.uses++

	var none BreakGlassPass

	return none, nil
}

// TestApplyBreakGlassOnlyPassesRuleFailed calls applyBreakGlass with
// onlyErrors set, as if the decision above it were wrong. Only a refusal of
// the kind ErrRuleFailed may pass, so no other refusal uses a pass.
func TestApplyBreakGlassOnlyPassesRuleFailed(t *testing.T) {
	t.Parallel()

	for name, refusalErr := range map[string]error{
		"a deny":           ErrDenied,
		"an engine down":   ErrUnavailable,
		"an invalid input": ErrInvalid,
	} {
		spy := &spyBreakGlassStore{uses: 0}
		var (
			svc Service
			run gateRun
			rec Record
		)

		svc.breakGlass, svc.now = spy, time.Now
		run.svc, run.onlyErrors = &svc, true
		run.refusal = &RefusalError{Err: refusalErr, Record: "", Messages: nil, Job: nil}

		key := BreakGlassKey{Holder: "prn-alice", Namespace: "acme", UnitID: "ws-1", Kind: OperationApply}

		stored := run.applyBreakGlass(t.Context(), &rec, key)

		if stored || spy.uses != 0 || run.refusal == nil || !errors.Is(run.refusal.Err, refusalErr) ||
			rec.BreakGlass != "" {
			t.Errorf("%s: uses = %d, refusal = %v, want no pass used and the refusal kept",
				name, spy.uses, run.refusal)
		}
	}
}

var errEngineDown = errors.New("engine down")

// TestDecideOnlyErrors calls decide directly and checks that onlyErrors is
// true only when a gate in error is the sole reason of the refusal. Each row
// holds one term of the rule: a deny, an engine failure, no error, an
// approval, a blocked gate.
func TestDecideOnlyErrors(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		denies, errs, approvals int
		blocked, engineDown     bool
		want                    bool
	}{
		"errors only":      {denies: 0, errs: 1, approvals: 0, blocked: false, engineDown: false, want: true},
		"denies and errs":  {denies: 1, errs: 1, approvals: 0, blocked: false, engineDown: false, want: false},
		"errs, engineDown": {denies: 0, errs: 1, approvals: 0, blocked: false, engineDown: true, want: false},
		"no errs, no deny": {denies: 0, errs: 0, approvals: 0, blocked: false, engineDown: false, want: false},
		"approvals + errs": {denies: 0, errs: 1, approvals: 1, blocked: false, engineDown: false, want: false},
		"blocked + errs":   {denies: 0, errs: 1, approvals: 0, blocked: true, engineDown: false, want: false},
	} {
		total := unitEffect{
			denies:    make([]string, tc.denies),
			errs:      make([]string, tc.errs),
			approvals: make([]string, tc.approvals),
			warns:     nil,
			blocked:   tc.blocked,
		}

		var (
			run gateRun
			rec Record
		)

		var stop error
		if tc.engineDown {
			stop = errEngineDown
		}

		run.decide(&rec, &total, stop)

		if run.onlyErrors != tc.want {
			t.Errorf("%s: onlyErrors = %v, want %v", name, run.onlyErrors, tc.want)
		}
	}
}

// TestApplyBreakGlassNoRefusalUsesNoPass calls applyBreakGlass with no
// refusal and onlyErrors set, as if the decision above it were wrong. Nothing
// is refused, so no pass is used and nothing panics.
func TestApplyBreakGlassNoRefusalUsesNoPass(t *testing.T) {
	t.Parallel()

	spy := &spyBreakGlassStore{uses: 0}
	var (
		svc Service
		run gateRun
		rec Record
	)

	svc.breakGlass, svc.now = spy, time.Now
	run.svc, run.onlyErrors, run.refusal = &svc, true, nil

	stored := run.applyBreakGlass(t.Context(), &rec,
		BreakGlassKey{Holder: "prn-alice", Namespace: "acme", UnitID: "ws-1", Kind: OperationApply})

	if stored || spy.uses != 0 || run.refusal != nil || rec.BreakGlass != "" {
		t.Errorf("uses = %d, refusal = %v, BreakGlass = %q, want no pass used and no change",
			spy.uses, run.refusal, rec.BreakGlass)
	}
}

// TestPassedRecordKeepsTheInput checks that passedRecord changes a copy only:
// a refused record that the caller stores never names a pass.
func TestPassedRecordKeepsTheInput(t *testing.T) {
	t.Parallel()

	var (
		rec   Record
		inErr PolicyResult
	)

	inErr.Error = true
	skipped := inErr
	skipped.Skipped = true

	var fine PolicyResult

	var unit UnitResult

	unit.Gates, unit.Result = []PolicyResult{inErr, skipped, fine}, ResultError
	rec.Units = []UnitResult{unit}
	rec.Result, rec.Warnings = ResultError, []string{"w"}

	out := passedRecord(rec, "bgp-aaaaaaaaaaaaaaaaaaaa")

	if rec.Result != ResultError || rec.BreakGlass != "" || len(rec.Warnings) != 1 ||
		rec.Units[0].Gates[0].BrokenBy != "" {
		t.Errorf("passedRecord changed its input: %+v", rec)
	}

	g := out.Units[0].Gates
	if out.Result != ResultWarn || out.BreakGlass != "bgp-aaaaaaaaaaaaaaaaaaaa" || g[0].BrokenBy == "" ||
		g[1].BrokenBy != "" || g[2].BrokenBy != "" {
		t.Errorf("passedRecord = %+v, want warn, the pass, and BrokenBy on the gate in error that is not skipped", out)
	}
}

// noIDUnits is a unit source that knows each unit and gives no stable ID.
type noIDUnits struct{ err error }

func (u noIDUnits) Unit(context.Context, identity.Object) (UnitInfo, error) {
	return UnitInfo{ID: "", Collection: "", Labels: nil}, u.err
}

// TestStableUnitNeedsAnID proves that a unit with no stable ID and an unknown
// unit get no key of a pass, before the constructor of the key checks it.
func TestStableUnitNeedsAnID(t *testing.T) {
	t.Parallel()

	unit, err := identity.UnitObject("opentofu", "acme", "web")
	if err != nil {
		t.Fatal(err)
	}

	for _, sourceErr := range []error{nil, ErrNotFound} {
		var s Service

		s.units = noIDUnits{err: sourceErr}

		var refusal *RefusalError
		if _, err = s.stableUnit(t.Context(), unit); !errors.As(err, &refusal) || !errors.Is(err, ErrInvalid) {
			t.Errorf("source error %v: stableUnit = %v, want a refusal of the kind ErrInvalid", sourceErr, err)
		}
	}
}

// TestUnknownGateInErrorReadsAsFinal proves that a gate of the installation in
// error that the run does not hold needs the stricter pass.
func TestUnknownGateInErrorReadsAsFinal(t *testing.T) {
	t.Parallel()

	var (
		run    gateRun
		rec    Record
		result PolicyResult
		unit   UnitResult
	)

	result.Policy, result.Mode, result.Error = PolicyID{Scope: InstallationScope(), ID: "gone"}, ModeEnforce, true
	unit.Gates = []PolicyResult{result}
	rec.Units = []UnitResult{unit}

	if !run.finalInError(&rec) {
		t.Error("finalInError = false for a gate that the run does not hold, want true")
	}
}
