package tofuhttp

import (
	"context"
	"crypto/md5" //nolint:gosec // The Content-MD5 header is the protocol's integrity check, not a security control.
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// writeStateRoutes returns the state write row of the address. A POST needs
// unit:write. The unlocked and forced overrides need their own actions, which
// the handler checks through the allowance (ADR 49, decision 6).
func (h *Handler) writeStateRoutes() []Route {
	return []Route{
		{
			Method:  http.MethodPost,
			Path:    statePath,
			Actions: []identity.Action{identity.ActionUnitWrite},
			Serve:   h.postState,
		},
	}
}

// postState serves POST: one state version streamed from the body. The write
// creates the workspace on first use, after the caller holds unit:manage on it
// (ADR 49, decision 5). Its ?ID= names the lock; a write without it needs an
// unlocked unit and the unlocked override.
func (h *Handler) postState(w http.ResponseWriter, r *http.Request, c call) {
	ctx := r.Context()

	lease, ok := bodygate.NewLease(h.gate, bodygate.StreamReservation(r))
	if !ok {
		h.writeBusy(w)

		return
	}

	defer lease.Release()

	ctx = workspace.WithBudget(ctx, lease)

	// The job of a job token is the origin of the version this write
	// publishes. Any other token passes no job. The stored token of the caller
	// lets the domain check the binding of a lock that the TFE API took.
	ctx = workspace.WithLockToken(workspace.WithJob(ctx, c.principal.JobTokenID()), c.principal.TokenID)

	sum, err := contentMD5(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	in := workspace.StreamInput{
		Holder: c.principal.Subject,
		LockID: r.URL.Query().Get("ID"),
		MD5:    sum,
	}

	ws, err := h.workspaceOf(ctx, c, func(ctx context.Context) error {
		return h.ws.AdmitFirstWrite(ctx, c.ref, in)
	})
	if err != nil {
		h.writeFirstRefusal(ctx, w, err, h.writeError)

		return
	}

	obj, err := unitObject(c.ref)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	allow, err := h.rules().Allowance(ctx, c.principal, ws, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if !h.writeGates(ctx, w, c, obj, ws) {
		return
	}

	auth := workspace.StreamAuthority{Allow: allow, Record: h.recordOverride(r, c.principal, obj)}

	_, err = h.ws.WriteState(ctx, ws.ID, in, auth, r.Body)
	if err != nil {
		h.rules().RecordOverrideRefusal(ctx, r, c.principal, obj, err)
		h.recordLockBindingRefusal(r, c, obj, err)
		h.writeStateRefusal(ctx, w, c, err)

		return
	}

	w.WriteHeader(http.StatusOK)
}

// writeGates runs the checks of a state write before the body streams: the
// binding of the lock, then the gates for a write that does not name the lock
// of the caller in its ?ID=. It reports whether the write may go on. A
// refusal is answered here.
func (h *Handler) writeGates(
	ctx context.Context, w http.ResponseWriter, c call, obj identity.Object, ws workspace.Workspace,
) bool {
	if h.refuseLockOfOtherToken(w, c.request, c, obj, ws) {
		return false
	}

	// A write under a lock that the caller holds met the gates at that lock,
	// a forced write too. Each other write met no gate at a lock, so the
	// gates run here, before the body streams and before the transaction.
	if holdsNamedLock(ws, c.request.URL.Query().Get("ID"), c.principal.Subject) {
		return true
	}

	return h.guardStateWrite(ctx, w, c, stateCheck{
		action: identity.ActionUnitWriteUnlocked, op: gate.OperationUnlockedWrite,
	})
}

// holdsNamedLock reports whether lockID names the current lock of ws and
// holder holds it. Only such a write skips the gates, because its lock met
// them.
//
// Defense in depth: the domain refuses a write whose lock ID is not the
// current lock of its holder. This check does not rely on that refusal: a
// lock ID that is empty, that names no lock, or that names the lock of
// another holder meets the gates here all the same.
func holdsNamedLock(ws workspace.Workspace, lockID, holder string) bool {
	return lockID != "" && ws.Lock.Locked() && ws.Lock.ID == lockID && ws.Lock.Holder == holder
}

// lockTakenByOtherToken reports whether the subject of p holds the lock of
// ws, the lock stores the token or the job that took it, and p is neither that
// token nor that job. A state write of p under such a lock is refused. A
// caller with no token ID and no job ID matches no stored ID, so it is
// refused too. A free workspace, a lock of another subject and a lock that
// stores no token and no job give false: the subject and lock ID rules apply
// to them.
func lockTakenByOtherToken(ws workspace.Workspace, p identity.Principal) bool {
	l := ws.Lock
	if !l.Locked() || l.Holder != p.Subject || (l.TokenID == "" && l.JobID == "") {
		return false
	}

	if l.TokenID != "" && p.TokenID == l.TokenID {
		return false
	}

	jobID := p.JobTokenID()

	return l.JobID == "" || jobID != l.JobID
}

// refuseLockOfOtherToken answers 423 with the lock info, and writes the
// denied unit:write entry, when another token or job of the subject of the
// caller took the lock of ws. It reports whether it answered. A lock that the
// HTTP backend takes stores no token, but a lock that the TFE API takes on the
// same unit can. A lock that stores no token and no job keeps the subject and
// lock ID rules, and the write goes on.
//
// Defense in depth: the workspace service refuses this write too. This check
// does not rely on that refusal, on the lock ID that the write names, or on
// the gates.
func (h *Handler) refuseLockOfOtherToken(
	w http.ResponseWriter, r *http.Request, c call, obj identity.Object, ws workspace.Workspace,
) bool {
	if !lockTakenByOtherToken(ws, c.principal) {
		return false
	}

	h.recordLockBindingDenied(r.Context(), r, c, obj)
	h.writeLocked(w, ws.Lock)

	return true
}

// recordLockBindingRefusal writes the denied unit:write entry of a write that
// the workspace service refused because another token or job took the lock.
// Each other error writes nothing here.
func (h *Handler) recordLockBindingRefusal(r *http.Request, c call, obj identity.Object, err error) {
	if errors.Is(err, workspace.ErrLockTokenMismatch) {
		h.recordLockBindingDenied(r.Context(), r, c, obj)
	}
}

// recordLockBindingDenied writes the denied unit:write entry of a state write
// by a token or a job that did not take the lock. A failed audit write is
// logged and counted by the recorder, and the write stays refused.
func (h *Handler) recordLockBindingDenied(ctx context.Context, r *http.Request, c call, obj identity.Object) {
	h.guard.Record(ctx, r, c.principal, refusal.Denial{
		Action: identity.ActionUnitWrite, Object: obj, Reason: "the lock was taken with another token or job",
		ReasonWithin: nil, Window: 0,
	})
}

// writeBusy answers a state write that arrived while the gate is full. It
// uses the plain error shape of the other routes.
func (h *Handler) writeBusy(w http.ResponseWriter) {
	bodygate.SetRetryAfter(w)
	http.Error(w, "server is busy: try again in one second", http.StatusServiceUnavailable)
}

// writeStateRefusal answers a refused POST. A lock held by another principal, or
// a write without the lock ID of a locked unit, answers 423 with the current
// lock info. A lock ID other than the current lock answers 409 with the current
// lock info (ADR 49, decision 6).
func (h *Handler) writeStateRefusal(ctx context.Context, w http.ResponseWriter, c call, refused error) {
	switch {
	case errors.Is(refused, workspace.ErrLocked), errors.Is(refused, workspace.ErrLockedByOther):
		h.writeHeld(ctx, w, c, refused)
	case errors.Is(refused, workspace.ErrLockMismatch):
		h.writeHeldOrConflict(ctx, w, c, refused)
	default:
		h.writeError(ctx, w, refused)
	}
}

// contentMD5 decodes the Content-MD5 header of a POST into the hex MD5 that the
// domain checks. A request without the header declares no MD5, and the bytes
// set it. A malformed header is refused as an invalid state.
func contentMD5(r *http.Request) (string, error) {
	raw := r.Header.Get("Content-MD5")
	if raw == "" {
		return "", nil
	}

	sum, err := base64.StdEncoding.DecodeString(raw)
	if err != nil || len(sum) != md5.Size {
		return "", fmt.Errorf("%w: Content-MD5 header", workspace.ErrInvalidState)
	}

	return hex.EncodeToString(sum), nil
}

// forceUnlockWorkspace serves an UNLOCK by a principal that does not hold the
// lock: a force-unlock (ADR 49, decision 6). It needs unit:write-forced. The
// unlock writes the fence version of a unit with state; a client-encrypted state
// unlocks unfenced only while the forced-write switches are on (ADR 44).
//
// expect is the lock that the release must end: the lock that the caller read
// on a locked workspace, or the lock of the record of the last release on a
// free workspace. On a free workspace the service answers success only for a
// repeat of the forced release of the caller, and changes nothing.
func (h *Handler) forceUnlockWorkspace(
	w http.ResponseWriter, r *http.Request, c call, ws workspace.Workspace, expect workspace.Lock,
) {
	ctx := r.Context()

	obj, err := unitObject(c.ref)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if !h.rules().Permits(ctx, c.principal, identity.ActionUnitWriteForced, obj) {
		h.writeError(
			ctx,
			w,
			fmt.Errorf("%w: force-unlock needs %s", identity.ErrDenied, identity.ActionUnitWriteForced),
		)

		return
	}

	allow, err := h.rules().Allowance(ctx, c.principal, ws, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if !h.guardStateWrite(ctx, w, c, stateCheck{action: identity.ActionUnitWriteForced, op: gate.OperationUnlock}) {
		return
	}

	record := func() error {
		return h.appendOverrideAudit(r, c.principal, obj, identity.ActionUnitWriteForced, "")
	}

	// The lock the caller saw is the one that must still be held: its ID and its
	// holder come from the same read. On a free workspace, expect names the lock
	// of the record of the last release, which a repeat must match.
	//
	// The job of a job token is the origin of the release: the state version
	// that the release publishes records it.
	_, _, err = h.ws.ForceUnlockLock(
		workspace.WithJob(ctx, c.principal.JobTokenID()),
		ws.ID,
		expect,
		c.principal.Subject,
		allow,
		record,
		h.forceUnlockEntry(r, c, obj),
	)
	if errors.Is(err, workspace.ErrLockedByOther) || errors.Is(err, workspace.ErrNotLocked) ||
		errors.Is(err, workspace.ErrLockMismatch) {
		h.writeHeldOrConflict(ctx, w, c, err)

		return
	}

	if err != nil {
		h.rules().RecordOverrideRefusal(ctx, r, c.principal, obj, err)
		h.writeError(ctx, w, err)

		return
	}

	w.WriteHeader(http.StatusOK)
}
