package gate

import (
	"context"
	"errors"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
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
		"a bad answer":     ErrUnavailable,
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
		blocked                 bool
		stop, fault             error
		want                    bool
	}{
		"errors only":      {denies: 0, errs: 1, approvals: 0, blocked: false, stop: nil, fault: nil, want: true},
		"denies and errs":  {denies: 1, errs: 1, approvals: 0, blocked: false, stop: nil, fault: nil, want: false},
		"a bad answer":     {denies: 0, errs: 1, approvals: 0, blocked: false, stop: errEngineDown, fault: errEngineDown, want: false},
		"no answer":        {denies: 0, errs: 1, approvals: 0, blocked: false, stop: ErrNoAnswer, fault: nil, want: true},
		"a stop and trust": {denies: 0, errs: 1, approvals: 0, blocked: false, stop: errEngineDown, fault: nil, want: false},
		"a hidden fault":   {denies: 0, errs: 1, approvals: 0, blocked: false, stop: ErrNoAnswer, fault: errEngineDown, want: false},
		"no answer + deny": {denies: 1, errs: 1, approvals: 0, blocked: false, stop: ErrNoAnswer, fault: nil, want: false},
		"no answer + rule": {denies: 0, errs: 1, approvals: 1, blocked: false, stop: ErrNoAnswer, fault: nil, want: false},
		"a fault, no stop": {
			denies: 0, errs: 0, approvals: 0, blocked: false, stop: nil, fault: errEngineDown, want: false,
		},
		"no errs, no deny": {denies: 0, errs: 0, approvals: 0, blocked: false, stop: nil, fault: nil, want: false},
		"approvals + errs": {denies: 0, errs: 1, approvals: 1, blocked: false, stop: nil, fault: nil, want: false},
		"blocked + errs":   {denies: 0, errs: 1, approvals: 0, blocked: true, stop: nil, fault: nil, want: false},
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

		run.engine.fault = tc.fault
		run.decide(&rec, &total, tc.stop)

		if run.onlyErrors != tc.want {
			t.Errorf("%s: onlyErrors = %v, want %v", name, run.onlyErrors, tc.want)
		}

		if refuse := tc.stop != nil || tc.denies+tc.errs+tc.approvals > 0; (run.refusal != nil) != refuse {
			t.Errorf("%s: refusal = %v, want a refusal %v", name, run.refusal, refuse)
		}

		// A fault never leaves the kind of a missing answer, which a pass can lift.
		if tc.fault != nil && run.refusal != nil && errors.Is(run.refusal, ErrNoAnswer) {
			t.Errorf("%s: refusal = %v, want no ErrNoAnswer next to a fault", name, run.refusal)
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

	inErr.Error, inErr.Mode = true, ModeEnforce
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
