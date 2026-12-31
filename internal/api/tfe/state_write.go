package tfe

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/jobattempt"
	"opendustpan.org/opendustpan/internal/token"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/workspace"
)

const (
	// maxStateCreateBytes bounds a state version create body: the base64
	// outputs document alone may hold 16 MiB.
	maxStateCreateBytes = 32 << 20
	// maxOutputNameLen caps one output name of the json-state-outputs
	// document, in bytes. The version keeps the document, so a longer
	// name is refused instead of stored.
	maxOutputNameLen = 256
	// inlineStateDetail is the 422 detail when a client sends the inline
	// state attribute, which the server never serves: state always follows
	// through the upload capability.
	inlineStateDetail = "inline state is not supported: upload through hosted-state-upload-url"
)

// stateVersionCreateAttributes are the attributes of a state version create:
// the serial, lineage, MD5 and force flag the server checks, the base64
// json-state-outputs document it keeps, and the inline state attributes it
// never serves. The json-state rendering is ignored by design: the server
// keeps the state itself from the upload and the outputs from this create.
type stateVersionCreateAttributes struct {
	Serial           *int64  `json:"serial"`
	Lineage          *string `json:"lineage"`
	MD5              *string `json:"md5"`
	Force            *bool   `json:"force"`
	State            *string `json:"state"`
	JSONState        *string `json:"json-state"`         //nolint:tagliatelle // The TFE wire name; it must not change.
	JSONStateOutputs *string `json:"json-state-outputs"` //nolint:tagliatelle // The TFE wire name; it must not change.
}

// stateVersionCreateData holds the data object of a state version create.
type stateVersionCreateData struct {
	Attributes stateVersionCreateAttributes `json:"attributes"`
}

// stateVersionCreateRequest is the body of a state version create.
type stateVersionCreateRequest struct {
	Data stateVersionCreateData `json:"data"`
}

// parseStateVersionCreate reads a state version create body into the NewState
// the service declares. The inline state attribute is not served: a client
// that sends it gets 422. Missing attributes get 422 too; the service checks
// the values.
func parseStateVersionCreate(body []byte) (workspace.NewState, error) {
	var req stateVersionCreateRequest

	if err := json.Unmarshal(body, &req); err != nil {
		return workspace.NewState{}, errInvalidBody
	}

	attrs := req.Data.Attributes

	if attrs.State != nil && *attrs.State != "" {
		return workspace.NewState{}, fmt.Errorf("%w: %s", errInvalidBody, inlineStateDetail)
	}

	if attrs.Serial == nil || attrs.Lineage == nil || attrs.MD5 == nil {
		return workspace.NewState{}, fmt.Errorf(
			"%w: state version needs serial, lineage and md5",
			workspace.ErrInvalidState,
		)
	}

	outputs, err := decodeStateOutputs(attrs.JSONStateOutputs)
	if err != nil {
		return workspace.NewState{}, err
	}

	force := attrs.Force != nil && *attrs.Force

	return workspace.NewState{
		Lineage: *attrs.Lineage,
		MD5:     *attrs.MD5,
		Outputs: outputs,
		Serial:  *attrs.Serial,
		Force:   force,
	}, nil
}

// decodeStateOutputs decodes the base64 json-state-outputs attribute into
// the opaque outputs document the state version keeps. A missing attribute
// means no outputs. Anything else that does not decode, or that is not the
// outputs shape the read routes render, fails with a 422 error. An output
// name over maxOutputNameLen bytes fails too: the version keeps the
// document, so a longer name is refused instead of stored. The CLI
// sends the flat map of outputs at the top level; the wrapped form stays
// accepted for versions stored before the flat shape was served.
func decodeStateOutputs(raw *string) ([]byte, error) {
	if raw == nil || *raw == "" {
		return nil, nil
	}

	decoded, err := base64.StdEncoding.DecodeString(*raw)
	if err != nil {
		return nil, fmt.Errorf("%w: json-state-outputs is not valid base64", workspace.ErrInvalidState)
	}

	outputs, err := parseStoredOutputs(decoded)
	if err != nil {
		return nil, fmt.Errorf("%w: json-state-outputs is not valid: %w", workspace.ErrInvalidState, err)
	}

	for name := range outputs {
		if len(name) > maxOutputNameLen {
			return nil, fmt.Errorf("%w: output name over %d bytes", workspace.ErrInvalidState, maxOutputNameLen)
		}
	}

	return decoded, nil
}

// readCreateBody reads a state version create body, bounded by
// maxStateCreateBytes. An oversized body answers 413, an unreadable one 422.
func (h *Handler) readCreateBody(w http.ResponseWriter, r *http.Request, lease *bodygate.Lease) ([]byte, bool) {
	body, err := io.ReadAll(
		io.LimitReader(http.MaxBytesReader(w, r.Body, maxStateCreateBytes), maxStateCreateBytes+1),
	)
	if err != nil {
		if tooLarge, ok := errors.AsType[*http.MaxBytesError](err); ok && tooLarge != nil {
			h.writeError(
				r.Context(),
				w,
				fmt.Errorf("%w: body over %d bytes", workspace.ErrTooLarge, maxStateCreateBytes),
			)
		} else if !h.refuseLate(w, r, lease) {
			h.writeError(r.Context(), w, errInvalidBody)
		}

		return nil, false
	}

	if int64(len(body)) > maxStateCreateBytes {
		h.writeError(
			r.Context(),
			w,
			fmt.Errorf("%w: body over %d bytes", workspace.ErrTooLarge, maxStateCreateBytes),
		)

		return nil, false
	}

	return body, true
}

// createStateVersion serves POST /api/v2/workspaces/{id}/state-versions. It
// declares the version with the caller as the holder and answers 201 with
// the state version document holding the absolute upload URLs. A caller
// without the lock gets 409.
func (h *Handler) createStateVersion(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	ctx := r.Context()

	lease, ok := h.hold(w, r, p.Subject, bodygate.Reservation(r, maxStateCreateBytes))
	if !ok {
		return
	}

	defer lease.Release()

	body, ok := h.readCreateBody(w, r, lease)
	if !ok {
		return
	}

	in, err := parseStateVersionCreate(body)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	id := workspace.ID(r.PathValue("id"))

	// A workspace that no collection holds takes no state. The check uses the
	// workspace that the allowance reads, so it adds no round trip.
	//
	// Defense in depth: BeginStateInCollection checks the membership too; this
	// check stays so that a service that lets the declare through still gets
	// the 409 of this layer.
	if err = h.requireEnabled(r, p, obj); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	allow, ws, err := h.allowance(ctx, p, id, obj)
	if err != nil {
		h.rules().RecordOverrideRefusal(ctx, r, p, obj, err)
		h.writeError(ctx, w, err)

		return
	}

	if err = h.requireMember(r, p, obj, ws); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	heldLockID, ok := h.declareGates(w, r, p, obj, ws)
	if !ok {
		return
	}

	// The domain reports each override the declare uses, before it writes: the
	// audit entry of that override is written by the record callback, and a
	// failed entry refuses the declare (ADR 41, decision 5).
	version := strconv.FormatInt(in.Serial, 10)
	record := func(override workspace.Override) error {
		return h.appendOverrideAudit(r, p, obj, tofuunit.OverrideAction(override), version)
	}

	// HeldLockID tells the domain that the gates did not run because the
	// caller held this lock at the read above. The domain and the store refuse
	// the declare when the workspace has another lock or none since then.
	auth := workspace.Authority{Allow: allow, Record: record, HeldLockID: heldLockID}

	// The job of a job token is the origin of the declared version, which the
	// finalize of that version reads. Any other token passes no job. The
	// stored token of the caller lets the domain check the binding of the
	// lock again.
	pending, err := h.workspaces.BeginStateInCollection(lockCallerContext(ctx, p), id, p.Subject, in, auth)
	if err != nil {
		if !h.recordCreateRefusal(r, p, obj, heldLockID, err) {
			h.writeInternal(ctx, w)
		} else if !h.writeChangeHold(ctx, w, p, obj.WithUnitID(id.String()), err) {
			h.writeError(ctx, w, h.lineageLockedDetail(ctx, id, p.Subject, err))
		}

		return
	}

	h.writeStateVersionCreate(ctx, w, r, pending)
}

// recordCreateRefusal writes the denied audit entries of a declare that the
// service refused with err. It returns false when an entry that the answer
// needs is lost.
func (h *Handler) recordCreateRefusal(
	r *http.Request, p identity.Principal, obj identity.Object, heldLockID string, err error,
) bool {
	h.rules().RecordOverrideRefusal(r.Context(), r, p, obj, err)
	h.recordServiceNoCollection(r, p, obj, err)
	h.recordLostLock(r, p, obj, heldLockID, err)
	h.recordLockBindingRefusal(r, p, obj, err)

	return h.recordClaimSerialRefusal(r, p, obj, err)
}

// recordClaimSerialRefusal writes the denied audit entry of a declare whose
// client serial does not follow the apply claim of the job, or whose claim has
// no base to compare with. It returns false when the entry is lost: the caller
// then answers 500, as writeUploadError does. The limiter key names the create,
// so a refused upload in the same window does not hide a refused create. Any
// other error writes no entry here.
func (h *Handler) recordClaimSerialRefusal(
	r *http.Request, p identity.Principal, obj identity.Object, err error,
) bool {
	var code, reason string

	switch {
	case staleClientSerial(err):
		code, reason = errcode.StateVersionStaleSerial, err.Error()
	case errors.Is(err, workspace.ErrBaseSuperseded):
		code, reason = errcode.StateVersionBaseSuperseded, errcode.StateVersionBaseSuperseded
	default:
		return true
	}

	return h.guard.RecordVersion(
		r.Context(), r, p,
		refusal.Denial{Action: identity.ActionUnitWrite, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0},
		refusal.VersionKey{Hint: refusal.KeyHint{Code: code + ".create", ByClient: false}, Version: ""},
	)
}

// recordLostLock writes the denied audit entry of a declare that skipped the
// gates under the lock heldLockID, when the domain or the store refused it
// because the workspace no longer has that lock. A declare that ran the gates
// writes no entry here: the gates wrote their own entries.
func (h *Handler) recordLostLock(
	r *http.Request, p identity.Principal, obj identity.Object, heldLockID string, err error,
) {
	if heldLockID == "" {
		return
	}

	if !errors.Is(err, workspace.ErrNotLocked) && !errors.Is(err, workspace.ErrLockedByOther) {
		return
	}

	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action:       identity.ActionUnitWriteUnlocked,
		Object:       obj,
		Reason:       "lock changed since the gate check",
		ReasonWithin: nil,
		Window:       0,
	})
}

// heldLockOf returns the ID of the lock of ws when the caller p took it, and
// an empty string otherwise. A declare under that lock skips the gates, and
// the domain checks that the workspace still has that lock.
func heldLockOf(ws workspace.Workspace, p identity.Principal) string {
	if !holdsLock(ws, p) {
		return ""
	}

	return ws.Lock.ID
}

// holdsLock reports whether the caller p took the lock of ws. Only a write of
// that caller skips the gates, because its lock met them and its access limit.
// The subject must match, and the caller must also match the binding of the
// lock: the stored access token that took it, or the job whose job token took
// it. Another token or another job of the same subject has its own access
// limit, and the lock met no check of that limit, so it does not pass as the
// holder.
//
// A lock with no binding, a console session, the bootstrap token and a caller
// with no token ID and no job ID never match. An empty ID names no one
// caller, so two such callers of one subject would match each other. Such a
// write runs the full guard.
//
// Defense in depth: the lock stores the token and the job, and the gates and
// the access limit run again here for each other caller. This check does not
// rely on the subject match of the lock, on the domain refusal of an unlocked
// write, or on the access limit at the lock.
func holdsLock(ws workspace.Workspace, p identity.Principal) bool {
	if !ws.Lock.Locked() || ws.Lock.Holder != p.Subject || ws.Lock.SetByRestore() {
		return false
	}

	if ws.Lock.TokenID != "" && p.TokenID == ws.Lock.TokenID {
		return true
	}

	jobID := p.JobTokenID()

	return ws.Lock.JobID != "" && jobID == ws.Lock.JobID
}

// declareGates runs the checks of a declare before the version exists: the
// binding of the lock, then the gates and the access limit for a caller that
// did not take the lock. It returns the ID of the lock that the caller took,
// or an empty string when the gates ran, and whether the declare may go on.
// A refusal is answered here.
func (h *Handler) declareGates(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, ws workspace.Workspace,
) (string, bool) {
	if h.refuseUnboundJob(w, r, p, obj) || h.refuseLockOfOtherToken(w, r, p, obj, ws) {
		return "", false
	}

	// A declare under the lock of the caller met the gates at that lock. Each
	// other declare met no gate at a lock, so the gates and the access limit
	// run here, before the version exists.
	//
	// Defense in depth: the domain refuses an unlocked write without the
	// switch and the permission. This check does not rely on that refusal: a
	// token with an access limit meets the limit here all the same.
	heldLockID := heldLockOf(ws, p)
	if heldLockID == "" && !h.guardStateWrite(
		w, r, p, obj, newStateCheck(identity.ActionUnitWriteUnlocked, gate.OperationUnlockedWrite),
	) {
		return "", false
	}

	// The lock met the gates, but a plan phase of a job may hold it too. The
	// job model runs on each declare under it.
	if heldLockID != "" && !h.guardJobWrite(w, r, p, obj) {
		return "", false
	}

	return heldLockID, true
}

// lockCallerContext returns ctx with the job and the stored token of p, so
// that the workspace service checks the binding of the lock again.
func lockCallerContext(ctx context.Context, p identity.Principal) context.Context {
	return workspace.WithLockToken(workspace.WithJob(ctx, p.JobMark()), p.TokenID)
}

// refuseUnboundJob answers 403 and writes the denied unit:write entry when a job
// token authenticated the caller and the request has no attempt of that job. It
// reports whether it answered. Such a write is never the write of a person.
//
// Defense in depth: the authentication binds the attempt, and the workspace service
// refuses a job with no attempt too. This check does not rely on either of them.
func (h *Handler) refuseUnboundJob(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) bool {
	if p.JobTokenID() == "" {
		return false
	}

	_, err := jobattempt.Of(r.Context(), p.JobTokenID())
	if err == nil {
		return false
	}

	err = fmt.Errorf("%w: %w", workspace.ErrJobWrite, err)
	h.recordLockBindingRefusal(r, p, obj, err)
	h.writeError(r.Context(), w, err)

	return true
}

// refuseLockOfOtherToken answers 409 with the lock conflict, and writes the
// denied unit:write entry, when another token or job of the subject of p took
// the lock of ws. It reports whether it answered. A lock that stores no token
// and no job keeps the subject rule, and the write goes on.
//
// Defense in depth: the workspace service refuses this write too. This check
// does not rely on that refusal, on the gates or on the access limit of the
// caller.
func (h *Handler) refuseLockOfOtherToken(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object, ws workspace.Workspace,
) bool {
	if !lockTakenByOtherToken(ws, p) {
		return false
	}

	h.recordLockBindingDenied(r, p, obj)
	h.writeClassError(r.Context(), w, lockConflict(ws.ID, lockHolderName(r.Context(), ws.Lock)))

	return true
}

// recordLockBindingRefusal writes the denied unit:write entry of a write that
// the workspace service refused because another token or job took the lock, or
// because the job of the write may not write state. Each other error writes
// nothing here.
func (h *Handler) recordLockBindingRefusal(r *http.Request, p identity.Principal, obj identity.Object, err error) {
	if errors.Is(err, workspace.ErrLockTokenMismatch) {
		h.recordLockBindingDenied(r, p, obj)
	}

	if errors.Is(err, workspace.ErrJobWrite) {
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action: identity.ActionUnitWrite, Object: obj, Reason: "the job may not write the state of the workspace",
			ReasonWithin: nil, Window: 0,
		})
	}
}

// lockTakenByOtherToken reports whether the subject of p holds the lock of
// ws, the lock stores the token or the job that took it, and p is neither that
// token nor that job. A state write of p under such a lock is refused. A
// caller with no token ID and no job ID matches no stored ID, so it is
// refused too. A free workspace, a lock of another subject and a lock that
// stores no token and no job, for a caller with no job, give false: the subject rule applies to them.
func lockTakenByOtherToken(ws workspace.Workspace, p identity.Principal) bool {
	l := ws.Lock
	if !l.Locked() || l.Holder != p.Subject {
		return false
	}

	// Defense in depth: no credential has the subject of this lock, and the
	// workspace service refuses it too. This check does not rely on them.
	if l.SetByRestore() {
		return true
	}

	// A lock that is not bound is the lock of a person. A job writes only under the
	// lock that it took.
	if !l.Bound() {
		return p.ClaimsJob()
	}

	if l.TokenID != "" && p.TokenID == l.TokenID {
		return false
	}

	jobID := p.JobTokenID()

	return l.JobID == "" || jobID != l.JobID
}

// lineageLockedDetail names the force-unlock command in a refused state
// upload while the caller holds the lock of the workspace: the CLI took the
// lock for the upload and does not release it after the refusal. The lock
// ID is the namespace and workspace name the CLI accepts. A lock of another
// holder is a lock of another job, so the error never tells the caller to
// clear it. An unlocked workspace, an unreadable workspace and any other
// error keep the error as is.
func (h *Handler) lineageLockedDetail(ctx context.Context, id workspace.ID, subject string, err error) error {
	if !errors.Is(err, workspace.ErrLineageMismatch) {
		return err
	}

	ws, readErr := h.workspaces.GetByID(ctx, id)
	if readErr != nil || !ws.Lock.Locked() || ws.Lock.Holder != subject {
		return err
	}

	return fmt.Errorf("%w: workspace stays locked, run tofu force-unlock %s to clear the lock", err, ws.Ref)
}

// writeStateVersionCreate writes the 201 create response: the state version
// document with the absolute upload URLs of the minted capability.
func (h *Handler) writeStateVersionCreate(
	ctx context.Context, w http.ResponseWriter, r *http.Request, pending workspace.PendingState,
) {
	doc, err := h.stateVersionDocument(r, pending.Version)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	base := h.ExternalBaseURL(r)
	id := pending.Version.ID.String()
	revealed := pending.Upload.Reveal()
	doc.Attributes.UploadURL = base + "/api/v2/state-uploads/" + id + "/" + revealed
	doc.Attributes.JSONUploadURL = base + "/api/v2/json-state-uploads/" + id + "/" + revealed

	h.writeJSON(ctx, w, http.StatusCreated, stateVersionDocument{Data: doc})
}

// parseUploadToken reads the capability in the token path value. A malformed
// token is denied as a 403, like a wrong one.
func parseUploadToken(r *http.Request) (token.Token, error) {
	tok, err := token.Parse(r.PathValue("token"))
	if err != nil {
		return token.Token{}, fmt.Errorf("%w: upload capability is not valid", workspace.ErrUploadDenied)
	}

	return tok, nil
}

// uploadState serves PUT /api/v2/state-uploads/{id}/{token}. It carries no
// Authorization header: the token in the path is the credential. A retry of
// a finalized upload with the same capability and the same content answers
// 200. A wrong capability answers 403, a lost lock 409 and a checksum
// mismatch 422.
func (h *Handler) uploadState(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object,
) {
	ctx := r.Context()

	tok, err := parseUploadToken(r)
	if err != nil {
		h.writeCapabilityDenial(w, r, "invalid upload capability format", err)

		return
	}

	id := workspace.StateVersionID(r.PathValue("id"))

	owner, checkErr := h.workspaces.CheckUpload(ctx, id, tok)
	if checkErr != nil {
		if errors.Is(checkErr, workspace.ErrUploadDenied) {
			h.writeCapabilityDenial(w, r, "upload capability check failed", checkErr)

			return
		}
		h.writeError(ctx, w, checkErr)

		return
	}

	if h.addressGate != nil {
		if gateErr := h.addressGate.CheckAddress(ctx, owner.Namespace); gateErr != nil {
			h.writeError(ctx, w, gateErr)

			return
		}
	}

	lease, ok := h.hold(w, r, owner.Holder, bodygate.StreamReservation(r))
	if !ok {
		return
	}

	defer lease.Release()

	ctx = workspace.WithBudget(ctx, lease)

	if _, err := h.workspaces.MergeStateUpload(ctx, id, tok, r.Body); err != nil {
		if h.refuseLate(w, r, lease) {
			return
		}

		h.writeUploadError(w, r, id, err)

		return
	}

	w.WriteHeader(http.StatusOK)
}

const stateUploadCapabilitySubject = "state-upload-capability"

// writeCapabilityDenial records a refused capability at installation scope
// and answers the refusal cause. A refusal whose audit entry is lost answers
// 500, as a verified refusal does: no capability refusal goes unrecorded.
func (h *Handler) writeCapabilityDenial(w http.ResponseWriter, r *http.Request, reason string, cause error) {
	var p identity.Principal
	p.Subject = stateUploadCapabilitySubject
	recorded := h.guard.RecordVersion(
		r.Context(),
		r,
		p,
		refusal.Denial{
			Action:       identity.ActionUnitWrite,
			Object:       identity.ServerObject(),
			Reason:       reason,
			ReasonWithin: nil,
			Window:       0,
		},
		refusal.VersionKey{Hint: refusal.KeyHint{Code: "", ByClient: true}, Version: ""},
	)
	if !recorded {
		// The recorder reports its own failed write.
		h.writeInternal(r.Context(), w)

		return
	}
	h.writeError(r.Context(), w, cause)
}

// writeUploadError answers a failed upload. A verified refusal whose audit entry is lost
// answers 500.
func (h *Handler) writeUploadError(w http.ResponseWriter, r *http.Request, id workspace.StateVersionID, cause error) {
	ctx := r.Context()

	denial, denied := uploadDenialOf(cause)
	if !denied {
		h.writeError(ctx, w, cause)

		return
	}

	if err := h.appendUploadDenial(r, id, denial); err != nil {
		if !errors.Is(err, errUploadAudit) {
			h.failAudit(ctx)
		}

		h.writeInternal(ctx, w)

		return
	}

	if errors.Is(cause, manuallock.ErrLocked) {
		h.writeUploadLocked(ctx, w, id, cause)

		return
	}

	if held, ok := errors.AsType[*workspace.WholeUnitHeldError](cause); ok && held != nil {
		h.writeUploadHeld(ctx, w, id, held)

		return
	}

	h.writeError(ctx, w, cause)
}

// uploadDenialOf returns the denied audit entry of the failed upload cause. It reports
// false for a failure that is no verified refusal, which leaves no entry.
func uploadDenialOf(cause error) (uploadDenial, bool) {
	d := uploadDenial{
		action: identity.ActionUnitWrite, reason: cause.Error(), code: errcode.StateVersionUploadDenied,
	}

	switch c, ok := classifyMerge(cause); {
	case ok:
		d.code, d.reason = c.code, c.code
	case errors.Is(cause, workspace.ErrOutsideClaim):
		// The job wrote an instance that its claim does not hold: a denial
		// of the verified holder, not only a bad document.
		d.code = errcode.StateVersionInvalid
	case errors.Is(cause, workspace.ErrSerialMismatch):
		// The job declared another serial than the one of its document. The
		// limiter key has its own code, so an upload outside the claim in the
		// same window does not hide this refusal.
		d.code = errcode.StateVersionInvalid + ".serial"
	case staleClientSerial(cause):
		// A replay or an older upload of the job under its claim.
		d.code = errcode.StateVersionStaleSerial
	case errors.Is(cause, manuallock.ErrLocked):
		// A manual lock that came after an unlocked declare stops its upload.
		d.code, d.reason = errcode.StateVersionUploadLocked, tofuunit.ReasonManualLock
		d.action = identity.ActionUnitWriteUnlocked
	case errors.Is(cause, workspace.ErrUploadDenied), errors.Is(cause, workspace.ErrJobWrite):
		// A verified capability refusal, or a job that ended or was canceled after
		// it declared the version: code and reason keep their values.
	default:
		return d, false
	}

	return d, true
}

// staleClientSerial reports whether err refuses the client serial of an upload
// under an apply claim.
func staleClientSerial(err error) bool {
	_, ok := errors.AsType[*workspace.StaleClientSerialError](err)

	return ok
}

// uploadHeldText is the detail of an upload that the claim of another job stopped.
// It is a fixed text: who sends an upload shows only the URL of the version, and
// the URL gives no permission to read the claims of the workspace.
const uploadHeldText = "Another job holds the workspace, and the server did not keep the state. " +
	"Wait for the other apply to finish. A person with unit:read and job:read sees the claim in " +
	"GET /runner/v1/workspaces/{id}/claims"

// writeUploadHeld answers 423 for an upload that the claim of another job stopped.
// The answer never holds the claim, its job or its case. The log line names them
// for the operator.
func (h *Handler) writeUploadHeld(
	ctx context.Context, w http.ResponseWriter, id workspace.StateVersionID, held *workspace.WholeUnitHeldError,
) {
	h.logger.InfoContext(ctx, "a claim of another job stopped a state upload",
		slog.String("version", id.String()), slog.String("claim", held.Claim),
		slog.String("job", held.Job), slog.String("case", string(held.Case)))

	h.writeClassError(ctx, w, errorClass{
		status: http.StatusLocked, title: "locked", detail: uploadHeldText,
		code: errcode.StateVersionWholeUnitLocked, args: nil,
	})
}

// uploadLockedText is the detail of an upload that a manual lock stopped. It is
// a fixed text: who sends an upload shows only the URL of the version, and the
// URL gives no permission to read the lock.
const uploadLockedText = "a manual lock stopped the upload, and the server did not keep the state. " +
	"A person with unit:read sees the lock in the field manualLock of the workspace in " +
	"GET /api/dustpan/v1/namespaces/{namespace}/units"

// writeUploadLocked answers 409 for an upload that a manual lock stopped. The
// answer never holds the holder, the object or the reason of the lock. The log
// line names the holder for the operator.
func (h *Handler) writeUploadLocked(
	ctx context.Context, w http.ResponseWriter, id workspace.StateVersionID, cause error,
) {
	holder := ""
	if manual, ok := errors.AsType[*manuallock.LockedError](cause); ok && manual != nil {
		holder = manuallock.SafeText(manual.Lock.Holder)
	}

	h.logger.InfoContext(ctx, "a manual lock stopped a state upload",
		slog.String("version", id.String()), slog.String("holder", holder))

	h.writeClassError(ctx, w, errorClass{
		status: http.StatusConflict, title: titleConflict, detail: uploadLockedText,
		code: errcode.StateVersionUploadLocked, args: nil,
	})
}

// uploadDenial is what the audit entry of a refused upload says.
type uploadDenial struct {
	action identity.Action
	reason string
	code   string
}

// appendUploadDenial attributes a verified capability to its stored holder.
// The version can still be pending when the merge fails.
func (h *Handler) appendUploadDenial(r *http.Request, id workspace.StateVersionID, d uploadDenial) error {
	ctx := r.Context()

	actor, err := h.workspaces.UploadActor(ctx, id)
	if err != nil {
		return fmt.Errorf("read state version %s for the denial entry: %w", id, err)
	}

	ws, err := h.workspaces.GetByID(ctx, actor.Workspace)
	if err != nil {
		return fmt.Errorf("read workspace of state version %s for the denial entry: %w", id, err)
	}

	obj, err := unitObject(ws.Ref)
	if err != nil {
		return err
	}

	// The holder of the capability is known only by the subject and the job
	// that the version recorded at create. The other facts of a principal
	// stay empty: no credential signed this request in.
	holder := identity.Principal{
		Subject: actor.Holder, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "",
		JobID: actor.Job,
	}

	if !h.guard.RecordVersion(
		ctx,
		r,
		holder,
		refusal.Denial{Action: d.action, Object: obj, Reason: d.reason, ReasonWithin: nil, Window: 0},
		refusal.VersionKey{Hint: refusal.KeyHint{Code: d.code, ByClient: false}, Version: id.String()},
	) {
		return errUploadAudit
	}
	return nil
}

var errUploadAudit = errors.New("record the upload refusal")

// uploadJSONState serves PUT /api/v2/json-state-uploads/{id}/{token}. It
// carries no Authorization header: the token in the path is the credential.
// The server reads the JSON rendering for the sensitive value paths that
// sensitive_values marks and keeps only those paths, never a value. The rest
// of the rendering is discarded.
func (h *Handler) uploadJSONState(
	w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object,
) {
	ctx := r.Context()

	tok, err := parseUploadToken(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	id := workspace.StateVersionID(r.PathValue("id"))

	owner, checkErr := h.workspaces.CheckJSONRenderingUpload(ctx, id, tok)
	if checkErr != nil {
		h.writeError(ctx, w, checkErr)

		return
	}

	if h.addressGate != nil {
		if gateErr := h.addressGate.CheckAddress(ctx, owner.Namespace); gateErr != nil {
			h.writeError(ctx, w, gateErr)

			return
		}
	}

	lease, ok := h.hold(w, r, owner.Holder, bodygate.Reservation(r, h.maxState))
	if !ok {
		return
	}

	defer lease.Release()

	discardErr := h.workspaces.DiscardJSONRendering(ctx, id, tok, r.Body)
	if discardErr != nil {
		if h.refuseLate(w, r, lease) {
			return
		}

		h.writeError(ctx, w, discardErr)

		return
	}

	w.WriteHeader(http.StatusOK)
}
