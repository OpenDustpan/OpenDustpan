package tfe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/holdername"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// lockRequestData holds the data object of a lock body.
type lockRequestData struct {
	Attributes lockRequestAttributes `json:"attributes"`
}

// lockRequestAttributes holds the reason in a lock body.
type lockRequestAttributes struct {
	Reason string `json:"reason"`
}

// lockRequestBody is the body of a lock request: the reason in
// data.attributes. Every other field is ignored. An empty or malformed body
// supplies no client reason.
type lockRequestBody struct {
	Data lockRequestData `json:"data"`
}

// lockReason reads the reason from the lock request body, or "" when the body
// holds none.
func lockReason(body []byte) string {
	if len(body) == 0 {
		return ""
	}

	var req lockRequestBody
	if err := json.Unmarshal(body, &req); err != nil {
		return ""
	}

	return req.Data.Attributes.Reason
}

// lockConflictDetail reports a held lock in the words go-tfe parses: the
// phrase "is locked by User" followed by the holder.
//
// The lock of a restore has no owner who can release it, so its detail also
// says what a person does.
func lockConflictDetail(id workspace.ID, holder string) string {
	if holder == workspace.RestoreLockHolder {
		return fmt.Sprintf("Workspace %s is locked by User %s. A job from before a restore gave no result. "+
			"Examine the resources of the workspace, then use force-unlock.", id, holder)
	}

	return fmt.Sprintf("Workspace %s is locked by User %s", id, holder)
}

const localLockReason = "local-without-wrapper"

var localLockID = regexp.MustCompile("^lock-[a-z2-7]{20}$")

func acquisitionReason(p identity.Principal, body []byte) string {
	if p.TokenID != "" && !p.ClaimsJob() && (p.Credential == "" || p.Credential == identity.CredentialAccessToken) {
		return localLockReason
	}

	return lockReason(body)
}

// Prefer the refusing revision. A later read can see a different holder.
func (h *Handler) refusingHolder(ctx context.Context, id workspace.ID, err error) string {
	if lock, ok := workspace.RefusingLock(err); ok {
		return lockHolderName(ctx, lock)
	}

	ws, readErr := h.workspaces.GetByID(ctx, id)
	if readErr != nil || !ws.Lock.Locked() {
		return ""
	}

	return lockHolderName(ctx, ws.Lock)
}

// Keep the detail that go-tfe parses. The ID is diagnostic only.
func (h *Handler) writeHeldLock(ctx context.Context, w http.ResponseWriter, id workspace.ID, lock workspace.Lock) {
	class := lockConflict(id, lockHolderName(ctx, lock))
	var meta jsonAPIErrorMeta
	if holdername.Shown(ctx) && lock.Locked() && lock.TokenID != "" && lock.JobID == "" &&
		lock.Reason == localLockReason && !lock.LockedAt.IsZero() && localLockID.MatchString(lock.ID) {
		meta.LockID = lock.ID
	}

	h.writeCodedMeta(ctx, w, class, meta)
}

// lockConflict returns the 409 of a workspace whose lock holder is another
// principal, with the detail of lockConflictDetail.
func lockConflict(id workspace.ID, holder string) errorClass {
	return errorClass{
		status: http.StatusConflict, title: titleConflict, detail: lockConflictDetail(id, holder),
		code: errcode.WorkspaceLocked, args: nil,
	}
}

// jobLockRefusal returns the 403 of an ordinary unlock by a job that
// the lock does not name. The detail names the holder and says who ends the
// lock. A wait does not help the job, so the answer is no lock conflict.
func jobLockRefusal(id workspace.ID, holder string) errorClass {
	return errorClass{
		status: http.StatusForbidden, title: titleForbidden,
		detail: lockConflictDetail(id, holder) + ". " + tofuunit.JobUnlockText,
		code:   errcode.AccessDenied, args: nil,
	}
}

// lockHolderName returns the holder of l as the caller of ctx may see it. The lock of
// a restore names no person, so each caller sees that a restore set it.
func lockHolderName(ctx context.Context, l workspace.Lock) string {
	if l.SetByRestore() {
		return l.Holder
	}

	return holdername.Name(ctx, l.Holder, l.JobID)
}

// requireEnabled returns an error that matches tofuunit.ErrPlacementOff when
// the Placer cannot check collections. It writes a denied entry for the
// refusal, so a user can ask why the write failed. A failed audit write is
// logged and counted by the recorder, and the call stays refused: the refusal
// does not depend on the entry.
func (h *Handler) requireEnabled(r *http.Request, p identity.Principal, obj identity.Object) error {
	err := h.placer.RequireEnabled(obj)
	if err == nil {
		return nil
	}

	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action: identity.ActionUnitWrite, Object: obj, Reason: "workspace placement is not enabled",
		ReasonWithin: nil, Window: 0,
	})

	return err
}

// requireMember refuses a write to a workspace that no collection holds. It
// returns an error that matches tofuunit.ErrPlacementOff when the Placer cannot
// check collections, and an error that matches collection.ErrNoCollection when
// ws is in no collection. ws is the workspace that the caller has just read, so
// the check adds no round trip.
//
// Defense in depth: the service checks the membership too; this check stays so
// that a service that lets the write through still gets the 409 of this layer.
func (h *Handler) requireMember(
	r *http.Request,
	p identity.Principal,
	obj identity.Object,
	ws workspace.Workspace,
) error {
	if err := h.requireEnabled(r, p, obj); err != nil {
		return err
	}

	if !ws.InCollection {
		h.recordNoCollection(r, p, obj)

		return fmt.Errorf("write to %s: %w", ws.Ref, collection.ErrNoCollection)
	}

	return nil
}

// recordNoCollection writes the denied entry of a write to a workspace that no
// collection holds. A failed audit write is logged and counted by the recorder,
// and the call stays refused: the refusal does not depend on the entry.
func (h *Handler) recordNoCollection(r *http.Request, p identity.Principal, obj identity.Object) {
	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action: identity.ActionUnitWrite, Object: obj, Reason: "workspace is in no collection",
		ReasonWithin: nil, Window: 0,
	})
}

// recordServiceNoCollection writes the denied entry for a refusal of the
// service with collection.ErrNoCollection and does nothing for any other
// error. The handler check of requireMember writes its own entry, so this
// entry is for the write that a race lets past that check.
//
// Defense in depth: requireMember refuses a workspace that its read showed in
// no collection; this entry does not rely on that read, so a refusal of the
// service after a race still leaves an entry.
func (h *Handler) recordServiceNoCollection(r *http.Request, p identity.Principal, obj identity.Object, err error) {
	if errors.Is(err, collection.ErrNoCollection) {
		h.recordNoCollection(r, p, obj)
	}
}

// lockWorkspace serves POST /api/v2/workspaces/{id}/actions/lock.
//
// The protocol carries no lock ID from the client, so CI jobs that share one
// workspace need distinct principals. The server mints the lock ID and
// records the subject of the caller as the holder. A lock on a held workspace
// answers 409 with a detail holding "is locked by User" and the holder. A
// lost compare-and-swap also answers so: the loser retries once, through the
// gates again, then reports the held lock, so the CLI waits and retries under
// -lock-timeout.
func (h *Handler) lockWorkspace(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()
	id := workspace.ID(r.PathValue("id"))

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		h.writeError(ctx, w, errInvalidBody)

		return
	}

	reason := acquisitionReason(p, body)

	// A held lock refuses the call with 409 whatever the gates say, and a CLI
	// that waits under -lock-timeout retries it. The answer comes from this
	// read alone: the handler never calls LockForJobInCollection for a lock that it saw
	// held. If the holder unlocks after the read, the caller gets 409 and
	// retries, so no call takes the lock without the gates. A retry writes no
	// new decision record.
	ws, err := h.lockTarget(ctx, id, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if ws.Lock.Locked() {
		h.writeHeldLock(ctx, w, id, ws.Lock)

		return
	}

	if err = h.requireMember(r, p, obj, ws); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	c := lockCall{w: w, r: r, p: p, obj: obj, id: id, reason: reason}
	if !h.lockOnce(ctx, c) {
		return
	}

	// The compare-and-swap was lost. Read the holder again: a held lock ends the
	// call with 409, and a free lock goes through the gates again.
	ws, err = h.lockTarget(ctx, id, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if ws.Lock.Locked() {
		h.writeHeldLock(ctx, w, id, ws.Lock)

		return
	}

	if err = h.requireMember(r, p, obj, ws); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if !h.lockOnce(ctx, c) {
		return
	}

	h.writeLockRefusal(ctx, c, workspace.ErrConcurrentModification)
}

// Do not return a holder or attempt a write for a different unit.
func (h *Handler) lockTarget(ctx context.Context, id workspace.ID, obj identity.Object) (workspace.Workspace, error) {
	ws, err := h.workspaces.GetByID(ctx, id)
	if err != nil {
		return workspace.Workspace{}, err
	}

	current, err := unitObject(ws.Ref)
	if err != nil || current != obj || ws.ID != id {
		return workspace.Workspace{}, workspace.ErrNotFound
	}

	return ws, nil
}

// lockCall holds the parts of one lock request.
type lockCall struct {
	w      http.ResponseWriter
	r      *http.Request
	p      identity.Principal
	obj    identity.Object
	id     workspace.ID
	reason string
}

// lockOnce takes the lock of a workspace that was free at the last read. The
// gates run before the LockForJobInCollection call. It answers every outcome itself and
// returns false, except a lost compare-and-swap: it then writes nothing and
// returns true, so that the caller can read the holder and try again. A win
// answers 200 with the workspace. A refusal answers 409 with a detail holding
// "is locked by User" and the holder, so the CLI waits and retries under
// -lock-timeout.
func (h *Handler) lockOnce(ctx context.Context, c lockCall) bool {
	if !h.guardStateWrite(c.w, c.r, c.p, c.obj, lockCheck()) {
		return false
	}

	locked, err := h.workspaces.LockForJobInCollection(
		workspace.WithLockToken(ctx, c.p.TokenID),
		c.id,
		c.p.Subject,
		c.reason,
		c.p.JobMark(),
	)

	switch {
	case err == nil:
		h.writeWorkspace(ctx, c.w, http.StatusOK, c.p, locked)
	case errors.Is(err, workspace.ErrLocked):
		h.writeLockRefusal(ctx, c, err)
	case errors.Is(err, workspace.ErrConcurrentModification):
		return true
	default:
		h.recordServiceNoCollection(c.r, c.p, c.obj, err)
		h.writeError(ctx, c.w, err)
	}

	return false
}

// writeLockRefusal answers a refused lock request with 409. A manual lock
// answers lock.locked and names the object, the holder and the reason in its
// own words. A lock of a tool answers workspace.locked, with the words that
// go-tfe parses.
func (h *Handler) writeLockRefusal(ctx context.Context, c lockCall, err error) {
	if manual, ok := errors.AsType[*manuallock.LockedError](err); ok {
		h.writeManualLock(ctx, c.w, manual)

		return
	}

	lock, ok := workspace.RefusingLock(err)
	if !ok {
		ws, readErr := h.lockTarget(ctx, c.id, c.obj)
		if readErr != nil {
			h.writeError(ctx, c.w, readErr)

			return
		}

		lock = ws.Lock
	}

	h.writeHeldLock(ctx, c.w, c.id, lock)
}

// unlockWorkspace serves POST /api/v2/workspaces/{id}/actions/unlock. The
// holder unlocks. An unlock by another principal answers 409 with a detail
// holding "is locked by User" and the holder. On an unlocked workspace, an
// unlock by the holder of the last normal release answers success with no
// change, because OpenTofu sends an unlock again when its answer is lost. The
// workspace service applies that rule. A job token ends only a lock that names
// its job: each other lock answers 403, from the read of the handler.
func (h *Handler) unlockWorkspace(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()
	id := workspace.ID(r.PathValue("id"))

	if p.ClaimsJob() && !h.permitJobUnlock(w, r, p, obj) {
		return
	}

	// The job of a job token is the origin of the release: the state version
	// that the release publishes records it.
	unlocked, err := h.workspaces.Unlock(
		workspace.WithLockToken(workspace.WithJob(ctx, p.JobMark()), p.TokenID), id, p.Subject,
	)
	if err != nil {
		h.refuseUnlock(w, r, p, obj, err)

		return
	}

	h.writeWorkspace(ctx, w, http.StatusOK, p, unlocked)
}

// permitJobUnlock reports whether the lock of the workspace lets the job token p
// send its unlock to the service. A lock that does not name the job of p answers
// 403 with one denied entry. A failed read answers its error. A free workspace
// passes, because the service answers it.
//
// Defense in depth: the workspace service refuses this unlock too. This check
// does not rely on that refusal.
func (h *Handler) permitJobUnlock(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) bool {
	ctx := r.Context()
	id := workspace.ID(r.PathValue("id"))

	ws, err := h.lockTarget(ctx, id, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return false
	}

	if ws.Lock.Locked() && (p.JobTokenID() == "" || !ws.Lock.TakenBy("", p.JobTokenID())) {
		h.recordLockBindingDenied(r, p, obj)
		h.writeClassError(ctx, w, jobLockRefusal(id, lockHolderName(ctx, ws.Lock)))

		return false
	}

	return true
}

// refuseUnlock answers an unlock that the service refused with err. A lock that
// another token or job took also gets the denied entry, and a job then reads
// who ends the lock.
func (h *Handler) refuseUnlock(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, err error,
) {
	ctx := r.Context()
	id := workspace.ID(r.PathValue("id"))
	otherBinding := errors.Is(err, workspace.ErrLockTokenMismatch)

	if otherBinding {
		h.recordLockBindingDenied(r, p, obj)
	} else if lock, ok := workspace.RefusingLock(err); ok && lock.SetByRestore() {
		h.guard.Record(ctx, r, p, refusal.Denial{
			Action: identity.ActionUnitWrite, Object: obj,
			Reason: "a restore set the lock: only a force-unlock ends it", ReasonWithin: nil, Window: 0,
		})
	}

	switch {
	case otherBinding && p.ClaimsJob():
		h.writeClassError(ctx, w, jobLockRefusal(id, h.refusingHolder(ctx, id, err)))
	case errors.Is(err, workspace.ErrLockedByOther):
		h.writeClassError(ctx, w, lockConflict(id, h.refusingHolder(ctx, id, err)))
	default:
		h.writeError(ctx, w, err)
	}
}

// recordLockBindingDenied writes the denied entry of an unlock or a state
// write by a token or a job that did not take the lock. A failed audit write
// is logged and counted by the recorder, and the call stays refused. The
// caller gets a lock conflict, or 403 for an unlock by another job.
func (h *Handler) recordLockBindingDenied(r *http.Request, p identity.Principal, obj identity.Object) {
	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action: identity.ActionUnitWrite, Object: obj, Reason: "the lock was taken with another token or job",
		ReasonWithin: nil, Window: 0,
	})
}

// forceUnlockAttributes holds the attributes of a force-unlock body. Every
// attribute is optional.
type forceUnlockAttributes struct {
	// Jobs binds a hold release to the openings the person saw.
	Jobs []string `json:"jobs"`

	Reason     string `json:"reason"`
	LockID     string `json:"lock-id"`     //nolint:tagliatelle // The TFE wire name; it must not change.
	LockHolder string `json:"lock-holder"` //nolint:tagliatelle // The TFE wire name; it must not change.
}

func (attrs forceUnlockAttributes) expectedLock() workspace.Lock {
	return workspace.Lock{
		LockedAt: time.Time{},
		ID:       attrs.LockID,
		Holder:   attrs.LockHolder,
		Reason:   "",
		TokenID:  "",
		JobID:    "",
	}
}

// forceUnlockData holds the data object of a force-unlock body.
type forceUnlockData struct {
	Attributes forceUnlockAttributes `json:"attributes"`
}

// forceUnlockBody is the body of a force-unlock request. `tofu force-unlock`
// sends none. Requests that name jobs require the exact fields.
type forceUnlockBody struct {
	Data forceUnlockData `json:"data"`
}

// parseForceUnlock reads the attributes of a force-unlock body. An empty body
// is valid. A body that is not valid JSON, a lock holder without a lock ID,
// and a reason that audit.ValidateReason refuses fail the request, so a
// check that the caller asked for never passes by silence.
func parseForceUnlock(body []byte) (forceUnlockAttributes, error) {
	var none forceUnlockAttributes

	if len(bytes.TrimSpace(body)) == 0 {
		return none, nil
	}

	var req forceUnlockBody
	if err := decodeForceUnlock(body, &req); err != nil {
		return none, errInvalidBody
	}

	attrs := req.Data.Attributes
	if attrs.LockHolder != "" && attrs.LockID == "" {
		return none, fmt.Errorf("%w: lock-holder needs lock-id", errInvalidBody)
	}

	if err := audit.ValidateReason(attrs.Reason); err != nil {
		return none, err
	}

	return attrs, nil
}

// forceUnlockEntry returns the audit entry of a force-unlock from the request
// fields. The workspace service sets the rest: the time, the namespace, the
// subject, the unit ID, the changes and the new state version.
func forceUnlockEntry(r *http.Request, p identity.Principal, obj identity.Object, reason string) audit.Entry {
	return tofuunit.Entry(r, p, obj, tofuunit.Detail{
		At: time.Time{}, Action: identity.ActionUnitWriteForced, Version: "", ValuePath: "",
		Kind: audit.KindChange, Outcome: audit.OutcomeSuccess, Reason: reason,
	})
}

func readForceUnlockAttributes(w http.ResponseWriter, r *http.Request) (forceUnlockAttributes, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		return forceUnlockAttributes{}, errInvalidBody
	}

	return parseForceUnlock(body)
}

// forceUnlockContext keeps the credential check and any agent declaration
// through the SQL hold check. The audit entry records only API or console
// for this route. A client header may restrict access but never grant it.
func forceUnlockContext(
	ctx context.Context, r *http.Request, p identity.Principal, entry *audit.Entry,
) context.Context {
	ctx = workspace.WithJob(ctx, p.JobMark())
	if !changehold.ReleasePerson(p, entry) {
		return changehold.RestrictHeldUnlock(ctx)
	}
	for _, line := range apidesc.HeaderValues(r, tofuunit.ChannelHeader) {
		for channel := range strings.SplitSeq(line, ",") {
			if changehold.AgentChannel(audit.Channel(strings.ToLower(strings.TrimSpace(channel)))) {
				return changehold.RestrictHeldUnlock(ctx)
			}
		}
	}

	return ctx
}

// forceUnlockWorkspace serves POST
// /api/v2/workspaces/{id}/actions/force-unlock. It releases the lock whoever
// holds it. The body is optional: `tofu force-unlock` sends none. A body can
// hold data.attributes.reason, which the audit entry of the release keeps,
// and data.attributes.lock-id and lock-holder, which name the lock that the
// caller saw. A lock that differs answers 409 and changes nothing. A
// force-unlock of an unlocked workspace answers 409, except a repeat of the
// last forced release by the same principal: the workspace service answers it
// with success and no change, because OpenTofu sends a force-unlock again
// when its answer is lost. A success writes one
// audit entry of the kind change in the transaction of the release, and one
// info log line with the action, the unit, the principal and the released
// holder, and never with the request path or query. The handler owns the
// logger through its Config.
func (h *Handler) forceUnlockWorkspace(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()
	id := workspace.ID(r.PathValue("id"))

	attrs, err := readForceUnlockAttributes(w, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// A request naming jobs requires an atomic hold release. Until this
	// route supports that transaction, never drop the list and perform
	// an ordinary force-unlock.
	if attrs.Jobs != nil {
		h.writeError(ctx, w, fmt.Errorf("%w: this route cannot yet release change holds", errInvalidBody))

		return
	}

	// One read gives the holder for the log and the switches of the
	// allowance. The domain reads the workspace again in its transaction.
	ws, err := h.workspaces.GetByID(ctx, id)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	holder := ""
	if ws.Lock.Locked() {
		holder = ws.Lock.Holder
	}

	allow, err := h.rules().Allowance(ctx, p, ws, obj)
	if err != nil {
		h.rules().RecordOverrideRefusal(ctx, r, p, obj, err)
		h.writeError(ctx, w, err)

		return
	}

	if !h.guardStateWrite(w, r, p, obj, forceUnlockCheck()) {
		return
	}

	// An unfenced release is an override. Its audit entry is written before the
	// release, and a failed entry stops it (ADR 41, decision 5).
	record := func() error { return h.appendOverrideAudit(r, p, obj, identity.ActionUnitWriteForced, "") }

	entry := forceUnlockEntry(r, p, obj, attrs.Reason)
	unlocked, _, err := h.workspaces.ForceUnlockLock(
		forceUnlockContext(ctx, r, p, &entry), id, attrs.expectedLock(), p.Subject, allow, record, entry,
	)
	if err != nil {
		h.rules().RecordOverrideRefusal(ctx, r, p, obj, err)
		h.rules().RecordJobUnlockRefusal(ctx, r, p, obj, err)
		if detail, held := tofuunit.ForceUnlockRefusal(err); held {
			h.writeClassError(ctx, w, errorClass{
				status: http.StatusConflict, title: titleConflict, detail: detail,
				code: errcode.WorkspaceLocked, args: nil,
			})
			return
		}

		h.writeError(ctx, w, err)

		return
	}

	h.logForceUnlock(ctx, p, obj, holder)

	h.writeWorkspace(ctx, w, http.StatusOK, p, unlocked)
}

// logForceUnlock writes the info line of a force-unlock that answered 200. A
// release with no holder at the read is a repeat of the last forced release.
// It changes nothing, so its line does not claim a release.
func (h *Handler) logForceUnlock(ctx context.Context, p identity.Principal, obj identity.Object, holder string) {
	if holder == "" {
		h.logger.InfoContext(
			ctx,
			"force-unlock repeated with no change",
			slog.String("action", "force-unlock"),
			slog.String("object", obj.String()),
			slog.String("principal", p.Subject),
		)

		return
	}

	h.logger.InfoContext(
		ctx,
		"force-unlock completed",
		slog.String("action", "force-unlock"),
		slog.String("object", obj.String()),
		slog.String("principal", p.Subject),
		slog.String("released", holder),
	)
}

// lockCheck is the state check of the lock of a workspace.
func lockCheck() stateCheck {
	return newStateCheck(identity.ActionUnitWrite, gate.OperationLock)
}

// forceUnlockCheck is the state check of a force-unlock of a workspace.
func forceUnlockCheck() stateCheck {
	return newStateCheck(identity.ActionUnitWriteForced, gate.OperationUnlock)
}
