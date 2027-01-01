package pulumi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// stateCheck says what a route writes: the action that the route needs and the
// operation kind of the write. state is what the write changes in the state of
// the stack, for an import and a restore. It is nil for each other write,
// because such a write holds no new state. stateErr is the error of the read of
// that change, and it refuses the write.
type stateCheck struct {
	action   identity.Action
	op       gate.OperationKind
	state    *gate.StateChange
	stateErr error
}

// checkImport is a `pulumi stack import` and each `pulumi state` command that
// sends a new deployment: it replaces the state of the stack.
func checkImport() stateCheck {
	return stateCheck{action: identity.ActionUnitWrite, op: gate.OperationStateImport, state: nil, stateErr: nil}
}

// checkRestore copies the checkpoint of an earlier stack version into a new
// update.
func checkRestore() stateCheck {
	return stateCheck{action: identity.ActionUnitWrite, op: gate.OperationRollback, state: nil, stateErr: nil}
}

// checkRename gives the stack and its state a new name.
func checkRename() stateCheck {
	return stateCheck{action: identity.ActionUnitManage, op: gate.OperationRename, state: nil, stateErr: nil}
}

// checkDelete is a `pulumi stack rm`: it removes the stack.
func checkDelete() stateCheck {
	return stateCheck{action: identity.ActionUnitManage, op: gate.OperationDelete, state: nil, stateErr: nil}
}

// checkCancel is a `pulumi cancel`: it ends the update of a holder with no
// lease, so it frees the stack.
func checkCancel() stateCheck {
	return stateCheck{action: identity.ActionUnitWrite, op: gate.OperationUnlock, state: nil, stateErr: nil}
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

	return stateCheck{action: identity.ActionUnitWrite, op: op, state: nil, stateErr: nil}, known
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

// expiredReason is the end reason of an update that waited too long for its
// start, and the reason of the denied entry of that start.
const expiredReason = "not started within 24 hours of its create"

// maxStartChecks is how many times one start checks the gates while their
// configuration changes between the check and the start.
const maxStartChecks = 3

// gatesMovedText is the message of a start whose gates changed after each of
// its checks.
const gatesMovedText = "The gates changed while the server checked this start, so the update did not start. " +
	"Run the command again. (error " + errcode.GateUnavailable + ")"

// guardStart asks the state guard before the update u starts, and returns the
// revision of the gates that the check read, for the store. When it returns
// false, the answer is written.
//
// Time can pass between the create and the start, and another principal can
// start the update. So this check does not rely on the check of the create.
// The gates run again when something that they read at the create changed. A
// job token always meets them: without that, a job that may only plan could
// save state through the update of a person.
func (h *Handler) guardStart(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, u stack.Update,
) (string, bool) {
	check, answer := h.checkPlan(w, r, p, obj, plannedWrite{kind: u.Kind, dryRun: u.DryRun})
	if answer != planAsks {
		return "", answer == planPasses
	}

	ctx := r.Context()

	out := h.admit.AdmitStart(ctx, stateWriteOf(r, p, obj, check), u.GateBasis, h.denialOf(r, p, obj, check))
	if !h.writeOutcome(ctx, w, out) {
		// Another person than the creator can meet a gate that lets the creator
		// pass. So the refusal of another person leaves the update.
		if out.GatesRefused() && createdBy(u, out.SubjectID) {
			h.endUnstarted(r, p, obj, u, "state.write refused the start with "+out.Code+
				", decision record "+string(out.Refusal.Record))
		}

		return "", false
	}

	return out.Revision, true
}

// createdBy reports whether the caller with the stable principal ID
// principalID created the update u. It compares the stable ID of the principal
// record and never the subject alone, because a deleted principal can be made
// again with the same subject. The empty ID of a principal with no record, and
// the empty ID of an update that stores none, never match.
//
// Defense in depth: the handler checks the ID before it ends an update. This
// check stays so that an update that names no stable creator is never ended,
// and it does not rely on any other layer.
func createdBy(u stack.Update, principalID string) bool {
	return u.CreatedByPrincipalID() != "" && u.CreatedByPrincipalID() == principalID
}

// endUnstarted ends the update u as canceled, so that nobody starts it later,
// and writes one audit entry with the update and the reason in the same
// transaction. A job token never
// ends an update, because the update can be the one of a person. The refusal of
// the start is answered on its own: a failed end is logged, and the next start
// is checked again.
func (h *Handler) endUnstarted(
	r *http.Request, p identity.Principal, obj identity.Object, u stack.Update, reason string,
) {
	if claimsJobToken(p) || u.Status != stack.StatusNotStarted {
		return
	}

	entry := changeEntry(changeAudit{request: r, principal: p, object: obj, action: identity.ActionUnitWrite})
	entry.Reason = "the server ended update " + u.ID.String() + " as canceled before its start: " + reason

	if _, err := h.updates.EndUnstarted(r.Context(), u.Ref, u.ID, reason, entry); err != nil {
		h.logger.WarnContext(r.Context(), "refused update not ended",
			slog.String("update", u.ID.String()), slog.Any("error", err))
	}
}

// startChecked checks the gates and starts the update id. The store refuses the
// start when the gates changed after the check, and the check runs again then.
// When it returns false, the answer is written.
func (h *Handler) startChecked(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, s updateStart,
) (stack.Started, bool) {
	var none stack.Started

	ctx := r.Context()

	for range maxStartChecks {
		u, err := h.unexpiredUpdate(r, p, obj, s)
		if err != nil {
			h.writeStateError(w, r, p, obj, err)

			return none, false
		}

		// An update that started or ended cannot start again: StartBy refuses
		// it, and the gates write no record for it. A job token meets the
		// check of its job for each update.
		if u.Status == stack.StatusNotStarted || claimsJobToken(p) {
			revision, ok := h.guardStart(w, r, p, obj, u)
			if !ok {
				return none, false
			}

			s.by.GateRevision = revision
		}

		started, err := h.updates.StartBy(ctx, s.ref, s.id, s.by, s.journal)
		if err == nil {
			return started, true
		}

		if !errors.Is(err, stack.ErrGatesChanged) {
			h.writeStateError(w, r, p, obj, err)

			return none, false
		}
	}

	h.guard.Record(ctx, r, p, refusal.Denial{
		Action: identity.ActionUnitWrite, Object: obj,
		Reason:       "state.write refused with " + errcode.GateUnavailable + ": the gates changed during each check",
		ReasonWithin: nil, Window: 0,
	})
	h.writeFailure(ctx, w, coded(http.StatusServiceUnavailable, gatesMovedText, errcode.GateUnavailable))

	return none, false
}

// unexpiredUpdate returns the update that s starts. It ends an update that
// waited too long on an authorized human attempt, and returns
// stack.ErrUpdateExpired then. A job token or another machine credential only
// gets the refusal and leaves the update. The gates write no record for such a
// start.
func (h *Handler) unexpiredUpdate(
	r *http.Request, p identity.Principal, obj identity.Object, s updateStart,
) (stack.Update, error) {
	u, err := h.updates.Get(r.Context(), s.ref, s.id)
	if err != nil {
		return stack.Update{}, err
	}

	// Another job can have the same subject. Match the job before the
	// lifetime check, even for previews and dry runs.
	if claimsJobToken(p) && (p.JobTokenID() == "" || u.JobID != p.JobTokenID()) {
		return stack.Update{}, fmt.Errorf("%w: update %s", stack.ErrJobNotOwn, s.id)
	}

	err = h.updates.RefuseExpired(u)
	if errors.Is(err, stack.ErrUpdateExpired) && p.ActsAsPerson() {
		h.endUnstarted(r, p, obj, u, expiredEndReason(u))
	}

	return u, err
}

// expiredEndReason is the end reason of an update that waited too long for
// its start. It names the reason and the time of the expiry.
func expiredEndReason(u stack.Update) string {
	return expiredReason + " (expired at " + u.ExpiredAt().UTC().Format(time.RFC3339) + ")"
}

// updateStart is one start request of an update: the update, who starts it and
// the journal version.
type updateStart struct {
	ref     stack.Ref
	id      stack.UpdateID
	by      stack.StartedBy
	journal int64
}

// guardUpdate asks the state guard about the update of plan before its create.
// It returns the basis of the decision, to store with the update, and the
// stable ID of the creator's principal record, or empty when the create met no
// gate or the caller has no record. When it returns false, the answer is
// written, as guardStateWrite does.
func (h *Handler) guardUpdate(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, plan stack.Plan,
) (updateGuardAnswer, bool) {
	check, answer := h.checkPlan(w, r, p, obj, plannedWrite{kind: plan.Kind, dryRun: plan.DryRun})
	if answer != planAsks {
		return updateGuardAnswer{basis: "", creatorID: ""}, answer == planPasses
	}

	out, ok := h.admitStateWrite(w, r, p, obj, check)
	if !ok {
		return updateGuardAnswer{basis: "", creatorID: ""}, false
	}

	return updateGuardAnswer{basis: out.Basis, creatorID: out.SubjectID}, true
}

// updateGuardAnswer is the answer of the gates before a create: the basis of
// the decision and the stable ID of the creator's principal record.
type updateGuardAnswer struct {
	basis     string
	creatorID string
}

// plannedWrite is what checkPlan reads of an update.
type plannedWrite struct {
	kind   stack.UpdateKind
	dryRun bool
}

// planAnswer is what checkPlan decides for an update.
type planAnswer int

const (
	// planRefused means that the update is refused, and the answer is written.
	// It is the zero value, so an answer that nobody set refuses.
	planRefused planAnswer = iota
	// planPasses means that the update writes no state and meets no gate.
	planPasses
	// planAsks means that the update meets the gates.
	planAsks
)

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

// checkPlan returns what the update plan writes, and whether its create and its
// start ask the gates.
//
// A preview and a dry run meet no gate, because they write no state. The
// client chooses the dry run, but the choice also holds for each later save:
// the server stores it with the update, and the update service and the store
// each refuse a checkpoint, a delta and a journal batch of a dry run.
func (h *Handler) checkPlan(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, plan plannedWrite,
) (stateCheck, planAnswer) {
	check, known := checkUpdate(plan.kind)

	// Defense in depth: the job token service sets the job and the credential
	// together, and the authorization rule of the job token refuses a principal
	// with only one of them. This check does not rely on either. It stays so that
	// the guard never reads a job token as the credential of a person.
	if claimsJobToken(p) && p.JobTokenID() == "" {
		h.refuseUpdate(w, r, p, obj, updateRefusal{
			action: check.action, code: errcode.GateDenied, why: "inconsistent job token", text: mixedJobTokenText,
		})

		return check, planRefused
	}

	if plan.kind == stack.KindPreview {
		return check, planPasses
	}

	// Defense in depth: the route table creates only the kinds that
	// checkUpdate knows. This check does not rely on the route table. It stays
	// so that a new route with a new kind never creates an update that no gate
	// saw. It comes before the dry run, so that no option of the client skips it.
	if !known {
		h.refuseUpdate(w, r, p, obj, updateRefusal{
			action: check.action, code: errcode.GateUnavailable, why: "unknown update kind", text: unknownKindText,
		})

		return check, planRefused
	}

	if plan.dryRun {
		return check, planPasses
	}

	return check, planAsks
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

// admitStateWrite is guardStateWrite that also returns the outcome. The outcome
// of an allowed write holds the ID of the decision record, or an empty ID when
// no gate wrote a record, and the basis of the decision.
func (h *Handler) admitStateWrite(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, check stateCheck,
) (stategate.Outcome, bool) {
	out := h.admit.Admit(r.Context(), stateWriteOf(r, p, obj, check), h.denialOf(r, p, obj, check))

	return out, h.writeOutcome(r.Context(), w, out)
}

// stateWriteOf returns the question for the gates. The facts of the group state
// are available only when the route read the change of the state. The server
// gives no fact that it did not read.
func stateWriteOf(r *http.Request, p identity.Principal, obj identity.Object, check stateCheck) stategate.Write {
	return stategate.Write{
		Principal: p, Unit: obj, Operation: check.op, Action: check.action, Source: gate.SourceCLI,
		State: check.state, StateErr: check.stateErr,
		BreakGlass: stategate.PassOf(r.Header.Values(stategate.BreakGlassHeader)),
	}
}

// denialOf returns the recorder of the audit entry of a refused write.
func (h *Handler) denialOf(
	r *http.Request, p identity.Principal, obj identity.Object, check stateCheck,
) stategate.Recorder {
	return func(ctx context.Context, reason, cause string) {
		h.guard.RecordKeyed(ctx, r, p, refusal.Denial{
			Action: check.action, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0,
		}, refusal.KeyHint{Code: cause, ByClient: false})
	}
}

// writeOutcome writes the answer of a write that out does not allow, and
// returns out.Allowed.
func (h *Handler) writeOutcome(ctx context.Context, w http.ResponseWriter, out stategate.Outcome) bool {
	switch {
	case out.Allowed:
		return true
	case out.Unavailable != nil:
		h.writeError(ctx, w, out.Unavailable)

		return false
	}

	// Each refusal answers 403, whatever its code: the write did not happen,
	// and the client must not retry it. errorCode and the message carry the
	// code that the admission chose. A code that the catalog does not know is
	// a bug of the server: writeFailure answers 500 with server.internal for
	// it, so the write stays refused.
	h.writeFailure(ctx, w, coded(http.StatusForbidden, out.Detail, out.Code))

	return false
}
