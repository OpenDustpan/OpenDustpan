package pulumi

import (
	"context"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/errcode"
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

// checkUpdate is the create of a `pulumi up`, `pulumi refresh` or `pulumi
// destroy`. It returns false for each other kind: a kind that this function
// does not know has no operation kind that a gate can read.
func checkUpdate(kind stack.UpdateKind) (stateCheck, bool) {
	op, known := map[stack.UpdateKind]gate.OperationKind{
		stack.KindUpdate:  gate.OperationApply,
		stack.KindRefresh: gate.OperationRefresh,
		stack.KindDestroy: gate.OperationDestroy,
	}[kind]

	return stateCheck{action: identity.ActionUnitWrite, op: op}, known
}

// unknownKindText is the message of the refusal of a create or a start whose kind
// has no operation kind at the gates.
const unknownKindText = "The server does not know the operation kind of this update, so the update is refused. " +
	"(error " + errcode.GateUnavailable + ")"

// mixedJobTokenText is the message of the refusal of a credential that names a
// job and is no job token, or that is a job token and names no job.
const mixedJobTokenText = "The credential does not match one job, so the update is refused. " +
	"(error " + errcode.GateDenied + ")"

// claimsJobToken reports whether p claims to be a job token: it names a job, or
// it has the credential of a job token.
func claimsJobToken(p identity.Principal) bool {
	return p.JobID != "" || p.Credential == identity.CredentialJobToken
}

// guardJobCreate asks the state guard about the update of plan before its
// create with a job token. It returns true when the create may go on. When it
// returns false, the answer is written.
//
// A job that did not pass its apply decision may only plan, so it creates a
// preview or a dry run and no update that writes state. The create of any other
// credential goes on with no check here.
func (h *Handler) guardJobCreate(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, plan stack.Plan,
) bool {
	return !claimsJobToken(p) || h.guardUpdate(w, r, p, obj, plan)
}

// guardJobStart asks the state guard before the update of the path starts with
// a job token. It returns true when the start may go on. When it returns false,
// the answer is written.
//
// Another principal can have created the update, and the start gives the lease
// that saves state. So this check does not rely on the check of the create:
// without it, a job that may only plan could save state through the update of a
// person.
func (h *Handler) guardJobStart(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) bool {
	if !claimsJobToken(p) {
		return true
	}

	u, ok := h.ownUpdate(w, r, p, obj)
	if !ok {
		return false
	}

	return h.guardUpdate(w, r, p, obj, stack.Plan{
		Kind: u.Kind, DryRun: u.DryRun, CreatedBy: u.CreatedBy, RestoredFrom: u.RestoredFrom, GitHead: u.GitHead,
	})
}

// ownUpdate reads the update of the path for a job. It returns true when this job
// made the update. When it returns false, the answer and the denied entry are
// written. The person who started the job, and another job of this person, have the
// subject of p too, so the check compares the job and never the subject.
//
// Defense in depth: the stack service compares the job too. This check does not
// rely on it, on the state guard or on the rule of job tokens.
func (h *Handler) ownUpdate(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) (stack.Update, bool) {
	var none stack.Update

	ref, id, ok := h.updateTarget(w, r)
	if !ok {
		return none, false
	}

	u, err := h.updates.Get(r.Context(), ref, id)
	if err == nil && (p.JobTokenID() == "" || u.JobID != p.JobTokenID()) {
		err = fmt.Errorf("%w: update %s", stack.ErrJobNotOwn, id)
	}

	if err != nil {
		h.writeStateError(w, r, p, obj, err)

		return none, false
	}

	return u, true
}

// guardUpdate asks the state guard about the update of plan, before its
// create or its start with a job token. It returns true when the request may go
// on. When it returns false, the answer is written, as guardStateWrite does.
//
// A preview and a dry run meet no gate, because they write no state. The
// client chooses the dry run, but the choice also holds for each later save:
// the server stores it with the update, and the update service and the store
// each refuse a checkpoint, a delta and a journal batch of a dry run.
func (h *Handler) guardUpdate(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, plan stack.Plan,
) bool {
	check, known := checkUpdate(plan.Kind)

	// Defense in depth: the job token service sets the job and the credential
	// together, and the authorization rule of the job token refuses a principal
	// with only one of them. This check does not rely on either. It stays so that
	// the guard never reads a job token as the credential of a person.
	if p.JobTokenID() == "" {
		h.refuseUpdate(w, r, p, obj, updateRefusal{
			action: check.action, code: errcode.GateDenied, why: "inconsistent job token", text: mixedJobTokenText,
		})

		return false
	}

	if plan.Kind == stack.KindPreview {
		return true
	}

	// Defense in depth: the route table creates only the kinds that
	// checkUpdate knows. This check does not rely on the route table. It stays
	// so that a new route with a new kind never creates an update that no gate
	// saw. It comes before the dry run, so that no option of the client skips it.
	if !known {
		h.refuseUpdate(w, r, p, obj, updateRefusal{
			action: check.action, code: errcode.GateUnavailable, why: "unknown update kind", text: unknownKindText,
		})

		return false
	}

	if plan.DryRun {
		return true
	}

	return h.guardStateWrite(w, r, p, obj, check)
}

// updateRefusal is a refusal of an update that this adapter makes itself: the
// action, the error code, the cause for the audit entry and the message.
type updateRefusal struct {
	action identity.Action
	code   string
	why    string
	text   string
}

// refuseUpdate answers 403 with the refusal and writes its audit entry.
func (h *Handler) refuseUpdate(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, u updateRefusal,
) {
	ctx := r.Context()

	h.guard.Record(ctx, r, p, refusal.Denial{
		Action: u.action, Object: obj, Reason: "state.write refused with " + u.code + ": " + u.why,
		ReasonWithin: nil, Window: 0,
	})
	h.writeFailure(ctx, w, coded(http.StatusForbidden, u.text, u.code))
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
	ctx := r.Context()

	// The facts of the group state stay not available: State is nil. The
	// server gives no fact that it did not read.
	out := h.admit.Admit(ctx, stategate.Write{
		Principal: p, Unit: obj, Operation: check.op, Action: check.action, Source: gate.SourceCLI,
		State: nil, StateErr: nil,
		BreakGlass: stategate.PassOf(r.Header.Values(stategate.BreakGlassHeader)),
	}, func(ctx context.Context, reason, cause string) {
		h.guard.RecordKeyed(ctx, r, p, refusal.Denial{
			Action: check.action, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0,
		}, refusal.KeyHint{Code: cause, ByClient: false})
	})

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
