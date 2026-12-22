package pulumi

import (
	"context"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// stateCheck says what a route writes: the action that the route needs and the
// operation kind of the write. The Pulumi routes give no state change: the
// server does not read the state of a Pulumi stack for the gates, so the
// facts of the group state are not available for these writes.
type stateCheck struct {
	action identity.Action
	op     gate.OperationKind
}

// checkImport is a `pulumi stack import` and each `pulumi state` command that
// sends a new deployment: it replaces the state of the stack.
func checkImport() stateCheck {
	return stateCheck{action: identity.ActionUnitWrite, op: gate.OperationStateImport}
}

// checkRestore copies the checkpoint of an earlier stack version into a new
// update.
func checkRestore() stateCheck {
	return stateCheck{action: identity.ActionUnitWrite, op: gate.OperationRollback}
}

// checkRename gives the stack and its state a new name.
func checkRename() stateCheck {
	return stateCheck{action: identity.ActionUnitManage, op: gate.OperationRename}
}

// checkDelete is a `pulumi stack rm`: it removes the stack.
func checkDelete() stateCheck {
	return stateCheck{action: identity.ActionUnitManage, op: gate.OperationDelete}
}

// checkCancel is a `pulumi cancel`: it ends the update of a holder with no
// lease, so it frees the stack.
func checkCancel() stateCheck {
	return stateCheck{action: identity.ActionUnitWrite, op: gate.OperationUnlock}
}

// guardStateWrite asks the state guard before the write of the route. It
// returns true when the write may go on. When it returns false, the answer is
// written: a refusal of a gate or an access limit answers 403 in the Pulumi
// error shape {"code": 403, "message": "..."}, with the code of the catalog in
// errorCode. The message holds the message of each gate, the error code and
// the ID of the decision record. A store that cannot take the decision record
// answers the 503 of every other write path. The admission writes the audit
// entry of each refusal.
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
	// The facts of the group state stay not available: State is nil. The
	// server gives no fact that it did not read.
	return h.answerOutcome(w, r, h.admit.Admit(r.Context(), stategate.Write{
		Principal: p, Unit: obj, Operation: check.op, Action: check.action, Source: gate.SourceCLI,
		State: nil, StateErr: nil,
	}, h.refusalRecorder(r, p, obj, check.action)))
}

// startTarget names the update that a request starts.
type startTarget struct {
	ref stack.Ref
	id  stack.UpdateID
}

// guardJobStart asks the state guard about the start of the update target when
// a job token starts it and the update writes state. The kind comes from the
// stored update, never from the request: the route of the start does not name
// it. When it returns false, the answer is written.
func (h *Handler) guardJobStart(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, target startTarget,
) bool {
	if p.JobID == "" && p.Credential != identity.CredentialJobToken {
		return true
	}

	u, err := h.updates.Get(r.Context(), target.ref, target.id)
	if err != nil {
		h.writeStateError(w, r, p, obj, err)

		return false
	}

	return !u.Mutates() || h.guardJobWrite(w, r, p, obj)
}

// guardJobWrite asks the state guard about an update that writes state. Only
// the job model runs here: the gates of state.write do not check an update of
// a person yet. It returns true when the update may go on. When it returns
// false, the answer and the audit entry are written, as for guardStateWrite.
//
// Defense in depth: the stack service checks the job at the start of the update
// too. This check does not rely on it.
func (h *Handler) guardJobWrite(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) bool {
	_, ok := h.answerOutcome(w, r, h.admit.AdmitUnderLock(r.Context(), stategate.Write{
		Principal: p, Unit: obj, Operation: gate.OperationApply, Action: identity.ActionUnitWrite,
		Source: gate.SourceCLI, State: nil, StateErr: nil,
	}, h.refusalRecorder(r, p, obj, identity.ActionUnitWrite)))

	return ok
}

// refusalRecorder returns the recorder of the denied entry of action on obj.
func (h *Handler) refusalRecorder(
	r *http.Request, p identity.Principal, obj identity.Object, action identity.Action,
) stategate.Recorder {
	return func(ctx context.Context, reason string) {
		h.guard.Record(ctx, r, p, refusal.Denial{
			Action: action, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0,
		})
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

	// Each refusal answers 403, whatever its code: the write did not happen,
	// and the client must not retry it. errorCode and the message carry the
	// code that the admission chose. A code that the catalog does not know is
	// a bug of the server: writeFailure answers 500 with server.internal for
	// it, so the write stays refused.
	h.writeFailure(ctx, w, coded(http.StatusForbidden, out.Detail, out.Code))

	return "", false
}
