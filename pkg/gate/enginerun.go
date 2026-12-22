package gate

import (
	"context"
	"errors"
	"slices"
)

// engineRun holds what the engine gave for the gates of one run. An error
// belongs to the check of one gate or to the evaluation of one unit, so that it
// never hides an answer about another gate or another unit.
type engineRun struct {
	// gateErrs holds the error of the check of each gate that the engine did not
	// check. No unit has an answer for such a gate.
	gateErrs map[PolicyID]error
	// unitErrs and answers have one item for each unit of the change. An answer
	// counts only when the error of its unit is nil.
	unitErrs []error
	answers  []Answer
	// fault is the first error that is not ErrNoAnswer. An engine that gives one
	// is not trusted, so the fault stops the change whichever gate or unit it
	// belongs to.
	fault error
}

// note keeps err as the fault when it is one.
func (e *engineRun) note(err error) {
	if e.fault == nil && err != nil && !errors.Is(err, ErrNoAnswer) {
		e.fault = err
	}
}

// answer returns the answer for the unit at index i, or nil when the engine
// gave none.
func (e *engineRun) answer(i int) *Answer {
	if i >= len(e.answers) || i >= len(e.unitErrs) || e.unitErrs[i] != nil {
		return nil
	}

	return &e.answers[i]
}

// errOf returns the error of the engine for the gate g and the unit at index i,
// or nil when the engine decided on it. The error of a gate that is not valid is
// the error of the gate, and not of the engine.
func (e *engineRun) errOf(i int, g *Gate) error {
	if g.State != StateValid {
		return nil
	}

	if err := e.gateErrs[g.PolicyID()]; err != nil {
		return err
	}

	if i < len(e.unitErrs) {
		return e.unitErrs[i]
	}

	return nil
}

// ask checks the gates of the run and evaluates them. It asks for each gate
// and for each unit, also after an error: a gate that the engine can decide on
// must not pass because the engine gave no answer about another one.
func (r *gateRun) ask(ctx context.Context, schemaOfGate func(*Gate) Schema) {
	r.engine = engineRun{
		gateErrs: nil, unitErrs: make([]error, len(r.units)), answers: make([]Answer, len(r.units)), fault: nil,
	}
	r.invalid, r.engine.gateErrs = r.svc.recheck(ctx, r.gates, schemaOfGate)

	for i := range r.gates {
		r.engine.note(r.engine.gateErrs[r.gates[i].PolicyID()])
	}

	if r.change.Point == PointStateWrite {
		// The units of a write have one schema, so one call asks for all of them.
		r.askUnits(ctx, Schema{Version: stateWriteSchema(), PathSets: nil}, 0, len(r.units), r.gates)

		return
	}

	for i := range r.units {
		u := &r.units[i]
		gates := slices.DeleteFunc(slices.Clone(r.gates), func(g Gate) bool {
			return !slices.Contains(u.scopes, g.Scope)
		})
		r.askUnits(ctx, schemaOfPathSets(r.change.Point, u.pathSets), i, i+1, gates)
	}
}

// askUnits asks the engine once for the units from index from up to index to,
// with each of gates that passed its check.
func (r *gateRun) askUnits(ctx context.Context, schema Schema, from, to int, gates []Gate) {
	checked := slices.DeleteFunc(slices.Clone(gates), func(g Gate) bool {
		return r.engine.gateErrs[g.PolicyID()] != nil
	})

	answers, err := r.svc.askEngine(ctx, r.change, schema, r.units[from:to], checked)
	r.engine.note(err)

	if err != nil {
		for i := from; i < to; i++ {
			r.engine.unitErrs[i] = err
		}

		return
	}

	// askEngine gives one answer for each unit.
	copy(r.engine.answers[from:to], answers)
}

// skips reports whether an error of the gate g counts as no match. err is the
// error of the engine for g, or nil for an error of the gate itself.
func skips(g *Gate, err error) bool {
	if g.OnError != OnErrorSkip {
		return false
	}

	// A bad answer, for example one that does not authenticate, is not
	// ErrNoAnswer: whoever sends it must not pass a gate.
	return err == nil || errors.Is(err, ErrNoAnswer)
}

// engineStop returns the error of the engine that stops the change, or nil. A
// fault stops it when a valid gate in enforce mode exists. No answer stops it
// when such a gate does not skip it for a unit of its scope.
func (r *gateRun) engineStop() error {
	for gi := range r.gates {
		g := &r.gates[gi]
		if g.Mode != ModeEnforce || g.State != StateValid {
			continue
		}

		if r.engine.fault != nil {
			return r.engine.fault
		}

		for i := range r.units {
			err := r.engine.errOf(i, g)
			if err != nil && !skips(g, err) && slices.Contains(r.units[i].scopes, g.Scope) {
				return err
			}
		}
	}

	return nil
}
