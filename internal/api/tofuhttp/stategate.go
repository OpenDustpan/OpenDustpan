package tofuhttp

import (
	"context"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// stateCheck says what a route writes: the action that the access limits read
// and the operation kind of the write.
type stateCheck struct {
	action identity.Action
	op     gate.OperationKind
	// state is the change that the write makes, read from the current state
	// and the new state, or nil when the route reads none.
	state *gate.StateChange
	// stateErr is the error of a read of the state that failed. The guard
	// then refuses the write: no gate sees an empty fact.
	stateErr error
}

// lostStateText is the first sentence of the refusal of a state version with
// no lock. OpenTofu sends such a version after it changed the resources, so a
// refusal can leave resources that no stored state records.
const lostStateText = "The server refused this state version, so resources may exist that no stored state records. " +
	"Run `tofu state push` again after the cause of the refusal is gone."

// guardStateWrite asks the state guard before the write of the route. It
// returns true when the write may go on. When it returns false, the answer is
// written: a refusal of a gate or an access limit answers 403 with the
// message as plain text, so that OpenTofu stops, holds no lock and does not
// retry. The text holds the message of each gate, the error code and the ID
// of the decision record. A store that cannot take the decision record
// answers the 503 of every other write path. The admission writes the audit
// entry of each refusal.
func (h *Handler) guardStateWrite(ctx context.Context, w http.ResponseWriter, c call, check stateCheck) bool {
	obj, err := unitObject(c.ref)
	if err != nil {
		h.writeError(ctx, w, err)

		return false
	}

	out := h.admit.Admit(ctx, stategate.Write{
		Principal: c.principal, Unit: obj, Operation: check.op, Action: check.action, Source: gate.SourceCLI,
		State: check.state, StateErr: check.stateErr,
		BreakGlass: stategate.PassOf(c.request.Header.Values(stategate.BreakGlassHeader)),
	}, h.refusalRecorder(c, obj, check.action))

	return h.answerOutcome(ctx, w, out, check.op)
}

// guardJobWrite asks the state guard about a state version that the caller
// writes under its own lock. The gates ran at that lock, so only the job model
// runs here. It returns true when the write may go on. When it returns false,
// the answer and the audit entry are written, as for guardStateWrite.
//
// Defense in depth: the workspace service checks the job of the write too.
// This check does not rely on it, and it runs before the body streams.
func (h *Handler) guardJobWrite(ctx context.Context, w http.ResponseWriter, c call, obj identity.Object) bool {
	out := h.admit.AdmitUnderLock(ctx, stategate.Write{
		Principal: c.principal, Unit: obj, Operation: gate.OperationApply, Action: identity.ActionUnitWrite,
		// The gates do not run here, so a pass of the request is not used.
		Source: gate.SourceCLI, State: nil, StateErr: nil, BreakGlass: "",
	}, h.refusalRecorder(c, obj, identity.ActionUnitWrite))

	return h.answerOutcome(ctx, w, out, gate.OperationUnlockedWrite)
}

// refusalRecorder returns the recorder of the denied entry of action on obj.
func (h *Handler) refusalRecorder(c call, obj identity.Object, action identity.Action) stategate.Recorder {
	return func(ctx context.Context, reason, cause string) {
		h.guard.RecordKeyed(ctx, c.request, c.principal, refusal.Denial{
			Action: action, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0,
		}, refusal.KeyHint{Code: cause, ByClient: false})
	}
}

// answerOutcome writes the answer of a refused write and reports whether the
// write may go on. op is the operation that the text of the refusal follows.
func (h *Handler) answerOutcome(
	ctx context.Context, w http.ResponseWriter, out stategate.Outcome, op gate.OperationKind,
) bool {
	switch {
	case out.Allowed:
		return true
	case out.Unavailable != nil:
		h.writeError(ctx, w, out.Unavailable)
	default:
		text := out.Detail
		if op == gate.OperationUnlockedWrite {
			text = lostStateText + " " + text
		}

		http.Error(w, text, http.StatusForbidden)
	}

	return false
}
