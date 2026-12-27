package tfe

import (
	"context"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// stateCheck says what a route writes: the action that the route needs and the
// operation kind of the write.
type stateCheck struct {
	action identity.Action
	op     gate.OperationKind
	// state is what the write changes in the state of the unit, or nil.
	state *gate.StateChange
	// stateErr is the error of the read of the state, or nil. The write is
	// refused when it is set.
	stateErr error
}

// newStateCheck returns the check of a write that holds no state change.
func newStateCheck(action identity.Action, op gate.OperationKind) stateCheck {
	return stateCheck{action: action, op: op, state: nil, stateErr: nil}
}

// guardStateWrite asks the state guard before the write of the route. It
// returns true when the write may go on. When it returns false, the answer is
// written: a refusal of a gate or an access limit answers 403 as a JSON:API
// error. OpenTofu reads 403 as a refusal, never as a held lock, so it stops
// and holds no lock. The detail holds the message of each gate, the error
// code and the ID of the decision record. A store that cannot take the
// decision record answers the 503 of every other write path. The admission
// writes the audit entry of each refusal.
func (h *Handler) guardStateWrite(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, check stateCheck,
) bool {
	_, ok := h.admitStateWrite(w, r, p, obj, check)

	return ok
}

// admitStateWrite is guardStateWrite that also returns the ID of the decision
// record of an allowed write, or an empty ID when no gate wrote a record. A
// write that keeps the record in its own audit entry uses it.
func (h *Handler) admitStateWrite(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, check stateCheck,
) (gate.RecordID, bool) {
	out := h.admit.Admit(r.Context(), stategate.Write{
		Principal: p, Unit: obj, Operation: check.op, Action: check.action, Source: gate.SourceCLI,
		State: check.state, StateErr: check.stateErr,
		BreakGlass: stategate.PassOf(r.Header.Values(stategate.BreakGlassHeader)),
	}, h.refusalRecorder(r, p, obj, check.action))

	return h.answerOutcome(w, r, out)
}

// guardJobWrite asks the state guard about a state version that the caller
// declares under its own lock. The gates ran at that lock, so only the job
// model runs here. It returns true when the declare may go on. When it returns
// false, the answer and the audit entry are written, as for guardStateWrite.
//
// Defense in depth: the workspace service checks the job of the declare too.
// This check does not rely on it.
func (h *Handler) guardJobWrite(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) bool {
	_, ok := h.answerOutcome(w, r, h.admit.AdmitUnderLock(r.Context(), stategate.Write{
		Principal: p, Unit: obj, Operation: gate.OperationApply, Action: identity.ActionUnitWrite,
		// The gates do not run here, so a pass of the request is not used.
		Source: gate.SourceCLI, State: nil, StateErr: nil, BreakGlass: "",
	}, h.refusalRecorder(r, p, obj, identity.ActionUnitWrite)))

	return ok
}

// refusalRecorder returns the recorder of the denied entry of action on obj.
func (h *Handler) refusalRecorder(
	r *http.Request, p identity.Principal, obj identity.Object, action identity.Action,
) stategate.Recorder {
	return func(ctx context.Context, reason, cause string) {
		h.guard.RecordKeyed(ctx, r, p, refusal.Denial{
			Action: action, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0,
		}, refusal.KeyHint{Code: cause, ByClient: false})
	}
}

// answerOutcome writes the answer of a refused write. It returns the ID of the
// decision record of an allowed write, and whether the write may go on.
func (h *Handler) answerOutcome(
	w http.ResponseWriter, r *http.Request, out stategate.Outcome,
) (gate.RecordID, bool) {
	ctx := r.Context()

	switch {
	case out.Allowed:
		return out.Record, true
	case out.Unavailable != nil:
		h.writeError(ctx, w, out.Unavailable)

		return "", false
	}

	var answer errcode.Answer

	answer, err := errcode.New(out.Code)
	if err != nil {
		faultlog.LogInternal(ctx, h.logger, "error code failed", faultlog.CauseUnclassified, out.Code)
		h.writeInternal(ctx, w)

		return "", false
	}

	h.writeAnswer(ctx, w, errorClass{
		status: http.StatusForbidden, title: titleForbidden, detail: out.Detail, code: answer.Code(), args: nil,
	}, answer, "")

	return "", false
}
