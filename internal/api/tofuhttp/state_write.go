package tofuhttp

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // The Content-MD5 header is the protocol's integrity check, not a security control.
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/api/tofuunit"
	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/internal/jobattempt"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// writeStateRoutes returns the state write row of the address. A POST needs
// unit:write. The unlocked and forced overrides need their own actions, which
// the handler checks through the allowance (ADR 49, decision 6).
func (h *Handler) writeStateRoutes() []Route {
	return []Route{
		{
			Method:    http.MethodPost,
			Path:      statePath,
			Actions:   []identity.Action{identity.ActionUnitWrite},
			LastWrite: true,
			Serve:     h.postState,
		},
	}
}

// postState serves POST: one state version streamed from the body. The write
// creates the workspace on first use, after the caller holds unit:manage on it
// (ADR 49, decision 5). Its ?ID= names the lock; a write without it needs an
// unlocked unit and the unlocked override.
func (h *Handler) postState(w http.ResponseWriter, r *http.Request, c call) {
	ctx := r.Context()

	lease, err := h.gate.Open(w, r, c.principal.Subject, bodygate.StreamReservation(r))
	if err != nil {
		h.writeBusy(w, err)

		return
	}

	defer lease.Release()

	ctx = workspace.WithBudget(ctx, lease)

	// The job of a job token is the origin of the version this write
	// publishes. Any other token passes no job. The stored token of the caller
	// lets the domain check the binding of a lock that the TFE API took.
	ctx = workspace.WithLockToken(workspace.WithJob(ctx, c.principal.JobMark()), c.principal.TokenID)

	sum, err := contentMD5(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	in := workspace.StreamInput{
		Holder: c.principal.Subject,
		LockID: r.URL.Query().Get("ID"),
		MD5:    sum, ExpectCurrent: nil,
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

	allow, err := h.allowance(ctx, c, ws, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	target := &writeTarget{obj: obj, ws: ws, lease: lease}

	body, expect, ok := h.writeBody(ctx, w, c, target)
	if !ok {
		return
	}

	// An unlocked write expects the current version that the gates read.
	in.ExpectCurrent = expect

	auth := workspace.StreamAuthority{Allow: allow, Record: h.recordOverride(r, c.principal, obj)}

	_, err = h.ws.WriteState(ctx, ws.ID, in, auth, body)
	if err != nil {
		h.refuseWrite(ctx, w, c, target, err)

		return
	}

	w.WriteHeader(http.StatusOK)
}

// allowance returns the overrides that the caller may use on ws. When the store
// does not answer the check of an override action, it writes the audit entry of
// the outage and returns the error.
func (h *Handler) allowance(
	ctx context.Context, c call, ws workspace.Workspace, obj identity.Object,
) (namespace.Overrides, error) {
	allow, err := h.rules().Allowance(ctx, c.principal, ws, obj)
	if err != nil {
		h.rules().RecordOverrideRefusal(ctx, c.request, c.principal, obj, err)

		return namespace.Overrides{}, err
	}

	// The rules asked for the right to write without the lock before the body, so
	// the check runs again after it. A write under its own lock does not use it.
	if allow.Unlocked && !holdsNamedLock(ws, c.request.URL.Query().Get("ID"), c.principal.Subject) {
		h.guard.Repeat(ctx, c.request, c.principal, identity.ActionUnitWriteUnlocked, obj)
	}

	return allow, nil
}

// refuseLate answers 503 for a body that arrived too slowly, or that found no memory
// for its next bytes, and reports whether it answered. A body that can never fit gets
// 413, because another try cannot succeed.
func (h *Handler) refuseLate(ctx context.Context, w http.ResponseWriter, lease *bodygate.Lease) bool {
	err := lease.Refusal()
	if err == nil {
		return false
	}

	if discardErr := lease.Discard(h.ws.MaxStateBytes()); discardErr != nil {
		h.logger.DebugContext(ctx, "the rest of a refused body did not arrive")
	}

	if errors.Is(err, bodygate.ErrNeverFits) {
		h.writeError(ctx, w, fmt.Errorf("%w: %w", workspace.ErrBudgetTooSmall, err))

		return true
	}

	h.writeBusy(w, err)

	return true
}

// refuseWrite answers a write that the workspace service did not store.
func (h *Handler) refuseWrite(
	ctx context.Context, w http.ResponseWriter, c call, target *writeTarget, err error,
) {
	if h.refuseLate(ctx, w, target.lease) {
		// A body that did not arrive in time is no refusal of the write, so it leaves
		// no entry.
		return
	}

	r, obj := c.request, target.obj

	h.rules().RecordOverrideRefusal(ctx, r, c.principal, obj, err)
	h.recordWriteRefusal(r, c, obj, err)
	h.writeStateRefusal(ctx, w, c, target.ws.ID, err)
}

// writeBody runs the checks of a state write before the transaction, and
// returns the body that a POST writes and the current version that the write
// expects, or false when the answer is written. A write under a
// lock that the caller holds met the gates at that lock, a forced write too,
// so its body streams and it expects no version. Each other write met no gate
// at a lock, so the gates run here, before the transaction. The read of the
// body for the gates charges lease, as the stream of the write does. A write
// of a job under its lock still meets the job model: a plan phase may hold the
// lock and may not write state.
func (h *Handler) writeBody(
	ctx context.Context, w http.ResponseWriter, c call, target *writeTarget,
) (io.Reader, *workspace.StateVersionID, bool) {
	r := c.request
	obj, ws, lease := target.obj, target.ws, target.lease

	// The binding of the lock runs first: a write under a lock that another
	// token of the subject took meets no other check.
	if h.refuseUnboundJob(w, r, c, obj) || h.refuseLockOfOtherToken(w, r, c, obj, ws) {
		return nil, nil, false
	}

	if holdsNamedLock(ws, r.URL.Query().Get("ID"), c.principal.Subject) {
		return r.Body, nil, h.guardJobWrite(ctx, w, c, obj)
	}

	unlocked := stateCheck{
		action: identity.ActionUnitWriteUnlocked, op: gate.OperationUnlockedWrite, state: nil, stateErr: nil,
	}

	// With the gates off, no gate reads a fact. The write streams as before,
	// and the admission still runs, so its record says that the gates are
	// off.
	if h.admit.Effective().Mode != stategate.ModeOn {
		return r.Body, nil, h.guardStateWrite(ctx, w, c, unlocked)
	}

	plain, state, stateErr := h.readWriteState(ctx, r, ws.ID, lease)

	if h.refuseLate(ctx, w, lease) {
		return nil, nil, false
	}

	// A body that the memory budget cannot hold is not a gate decision: the
	// answer is the one of a stream write that meets the same budget.
	if errors.Is(stateErr, workspace.ErrBusy) || errors.Is(stateErr, workspace.ErrBudgetTooSmall) {
		h.writeError(ctx, w, stateErr)

		return nil, nil, false
	}

	unlocked.state, unlocked.stateErr = state, stateErr

	if !h.guardStateWrite(ctx, w, c, unlocked) {
		return nil, nil, false
	}

	// Defense in depth: the guard refuses a write whose state it could not
	// read. This check stays so that a guard that lets such a write pass
	// never writes a body that the server did not read.
	if state == nil {
		h.writeError(ctx, w, fmt.Errorf("%w: the state of the write was not read", gate.ErrUnavailable))

		return nil, nil, false
	}

	current := workspace.StateVersionID(state.Current)

	return bytes.NewReader(plain), &current, true
}

// readWriteState reads the body of a write that meets the gates, at most the
// size of one state version and for at most stategate.StateReadTimeout, and the change
// that it makes in the state of the workspace id. It returns the error of the
// read when the body or the change cannot be read: the guard then refuses
// the write. A body or a state above a limit gives an error that wraps
// gate.ErrLimit. A state in the encryption envelope of the client gives the
// change of a client-encrypted state, with no resource data. Each byte of the
// body that it reads charges lease first, so the bytes that it holds count
// against the memory budget of the bodies in flight. A refusal of the budget
// gives an error that wraps workspace.ErrBusy or workspace.ErrBudgetTooSmall.
func (h *Handler) readWriteState(
	ctx context.Context, r *http.Request, id workspace.ID, lease *bodygate.Lease,
) ([]byte, *gate.StateChange, error) {
	plain, err := readInTime(
		r,
		stateRead{limit: h.ws.MaxStateBytes(), timeout: stategate.StateReadTimeout, lease: lease},
	)
	if err != nil {
		return nil, nil, err
	}

	rc, err := h.ws.ReadWriteChange(ctx, id, plain)
	if err != nil {
		// A state over a bound is a limit and not a fault of the store. The
		// refusal then has the code gate.limit.
		if errors.Is(err, workspace.ErrTooManyResources) || errors.Is(err, workspace.ErrTooLarge) ||
			errors.Is(err, workspace.ErrStateBound) {
			return nil, nil, fmt.Errorf("%w: read the state change of the write: %w", gate.ErrLimit, err)
		}

		return nil, nil, fmt.Errorf("read the state change of the write: %w", err)
	}

	if rc.Encrypted {
		// A state that the client encrypted is a known condition. The facts
		// are not available, the record says why, and the write goes on under
		// the gates that apply.
		return plain, gate.ClientEncryptedChange(string(rc.Current)), nil
	}

	return plain, &gate.StateChange{
		Current: string(rc.Current), Resources: rc.Resources, Removed: rc.Removed, Unavailable: "",
	}, nil
}

// stateRead bounds the read of one body: its size, its time and the memory
// budget that it charges.
type stateRead struct {
	lease   *bodygate.Lease
	limit   int64
	timeout time.Duration
}

// readInTime reads the body of a write that meets the gates, at most the size
// limit and for at most the timeout of b. The lease sets and removes the deadline of
// the connection: a writer that cannot set it refuses the write, and the rest of a
// refused body keeps a deadline.
func readInTime(r *http.Request, b stateRead) ([]byte, error) {
	b.lease.FinishIn(b.timeout)

	plain, err := readCharged(io.LimitReader(r.Body, b.limit+1), b.lease)
	if err != nil {
		return nil, fmt.Errorf("read the state of the write: %w", err)
	}

	if int64(len(plain)) > b.limit {
		return nil, fmt.Errorf("%w: the state of the write is above %d bytes", gate.ErrLimit, b.limit)
	}

	return plain, nil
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
	return lockID != "" && ws.Lock.Locked() && !ws.Lock.SetByRestore() && ws.Lock.ID == lockID &&
		ws.Lock.Holder == holder
}

// lockTakenByOtherToken reports whether the subject of p holds the lock of
// ws, the lock stores the token or the job that took it, and p is neither that
// token nor that job. A state write of p under such a lock is refused. A
// caller with no token ID and no job ID matches no stored ID, so it is
// refused too. A job is refused under a lock that stores no token and no job.
// A free workspace, a lock of another subject and such a lock for a caller with
// no job give false: the subject and lock ID rules apply to them.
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
	h.writeLocked(r.Context(), w, ws.Lock)

	return true
}

// refuseUnboundJob answers 403 and writes the denied unit:write entry when a job
// token authenticated the caller and the request has no attempt of that job. It
// reports whether it answered. Such a write is never the write of a person.
//
// Defense in depth: the authentication binds the attempt, and the workspace service
// refuses a job with no attempt too. This check does not rely on either of them.
func (h *Handler) refuseUnboundJob(
	w http.ResponseWriter, r *http.Request, c call, obj identity.Object,
) bool {
	if c.principal.JobTokenID() == "" {
		return false
	}

	_, err := jobattempt.Of(r.Context(), c.principal.JobTokenID())
	if err == nil {
		return false
	}

	err = fmt.Errorf("%w: %w", workspace.ErrJobWrite, err)
	h.recordLockBindingRefusal(r, c, obj, err)
	h.writeError(r.Context(), w, err)

	return true
}

// recordWriteRefusal writes the denied unit:write entry of a write that the
// workspace service refused because of the binding of the lock or a live claim.
func (h *Handler) recordWriteRefusal(r *http.Request, c call, obj identity.Object, err error) {
	h.recordLockBindingRefusal(r, c, obj, err)
	h.recordClaimRefusal(r, c, obj, err)
}

// recordLockBindingRefusal writes the denied unit:write entry of a write that
// the workspace service refused because another token or job took the lock, or
// because the job of the write may not write state. Each other error writes
// nothing here.
func (h *Handler) recordLockBindingRefusal(r *http.Request, c call, obj identity.Object, err error) {
	if errors.Is(err, workspace.ErrLockTokenMismatch) {
		h.recordLockBindingDenied(r.Context(), r, c, obj)
	}

	if errors.Is(err, workspace.ErrJobWrite) {
		h.guard.Record(r.Context(), r, c.principal, refusal.Denial{
			Action: identity.ActionUnitWrite, Object: obj, Reason: "the job may not write the state of the workspace",
			ReasonWithin: nil, Window: 0,
		})
	}
}

// recordClaimRefusal writes the denied unit:write entry of a write that a live
// claim of a runner job refuses, or whose base is superseded. Each other error
// writes nothing here. The entry names no claim: the answer does.
func (h *Handler) recordClaimRefusal(r *http.Request, c call, obj identity.Object, err error) {
	var reason string

	switch {
	case errors.Is(err, workspace.ErrClaimEnded):
		reason = "the apply claim ended"
	case errors.Is(err, workspace.ErrWholeUnitLocked):
		reason = "an apply holds the workspace"
	case errors.Is(err, workspace.ErrBaseSuperseded):
		reason = "another version became current after the base of the claim"
	default:
		return
	}

	h.guard.Record(r.Context(), r, c.principal, refusal.Denial{
		Action: identity.ActionUnitWrite, Object: obj, Reason: reason,
		ReasonWithin: nil, Window: 0,
	})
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

// writeBusy answers a state write that gets no reservation, or that loses it. It
// uses the plain error shape of the other routes.
func (h *Handler) writeBusy(w http.ResponseWriter, err error) {
	bodygate.SetRetryAfter(w)
	http.Error(w, err.Error()+": try again in one second", http.StatusServiceUnavailable)
}

// writeStateRefusal answers a refused POST. A lock held by another principal, or
// a write without the lock ID of a locked unit, answers 423 with the current
// lock info. A lock ID other than the current lock answers 409 with the current
// lock info (ADR 49, decision 6).
func (h *Handler) writeStateRefusal(
	ctx context.Context,
	w http.ResponseWriter,
	c call,
	id workspace.ID,
	refused error,
) {
	switch {
	case errors.Is(refused, workspace.ErrLocked), errors.Is(refused, workspace.ErrLockedByOther):
		h.writeHeld(ctx, w, c, id, refused)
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

	// The guard writes the audit entry of a refusal and of an outage. A denial
	// answers 403, an outage 503 and any other error 500.
	if err = h.guard.Authorize(ctx, r, c.principal, identity.ActionUnitWriteForced, obj); err != nil {
		h.writeError(ctx, w, fmt.Errorf("force-unlock needs %s: %w", identity.ActionUnitWriteForced, err))

		return
	}

	h.releaseForced(w, r, c, &forcedRelease{obj: obj, ws: ws, expect: expect})
}

// forcedRelease is one force-unlock: the object of the unit, its workspace and
// the lock that the release must end. The request has no state, so it reserves
// no body.
type forcedRelease struct {
	obj    identity.Object
	ws     workspace.Workspace
	expect workspace.Lock
}

// releaseForced does the force-unlock of target for a caller that may do it. It still
// names the job of the caller to the service, and records the refusal of a job by the
// service.
//
// Defense in depth: the guard refuses each force-unlock by a job before this step.
// These two parts do not rely on it.
func (h *Handler) releaseForced(w http.ResponseWriter, r *http.Request, c call, target *forcedRelease) {
	ctx := r.Context()
	obj, ws, expect := target.obj, target.ws, target.expect

	allow, err := h.allowance(ctx, c, ws, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if !h.guardStateWrite(ctx, w, c, stateCheck{
		action: identity.ActionUnitWriteForced, op: gate.OperationUnlock, state: nil, stateErr: nil,
	}) {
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
		workspace.WithJob(ctx, c.principal.JobMark()),
		ws.ID,
		expect,
		c.principal.Subject,
		allow,
		record,
		h.forceUnlockEntry(r, c, obj),
	)
	if err != nil {
		h.rules().RecordJobUnlockRefusal(ctx, r, c.principal, obj, err)
	}

	if errors.Is(err, workspace.ErrLockedByOther) || errors.Is(err, workspace.ErrNotLocked) ||
		errors.Is(err, workspace.ErrLockMismatch) {
		h.writeHeldOrConflict(ctx, w, c, err)

		return
	}

	if err != nil {
		h.rules().RecordOverrideRefusal(ctx, r, c.principal, obj, err)
		if detail, held := tofuunit.ForceUnlockRefusal(err); held {
			http.Error(w, detail, http.StatusConflict)
			return
		}

		h.writeError(ctx, w, err)

		return
	}

	w.WriteHeader(http.StatusOK)
}

// writeTarget is the unit of a state write: its object, its workspace and
// the reservation of its body.
type writeTarget struct {
	obj   identity.Object
	ws    workspace.Workspace
	lease *bodygate.Lease
}

// stateReadChunk is the size of one read of readCharged.
const stateReadChunk = 32 << 10

// readCharged reads r to its end. It charges lease with the bytes of each read
// before it keeps them. A read that the lease cannot hold returns an error that
// wraps workspace.ErrBudgetTooSmall when the bytes can never fit, else
// workspace.ErrBusy.
func readCharged(r io.Reader, lease *bodygate.Lease) ([]byte, error) {
	var out bytes.Buffer

	chunk := make([]byte, stateReadChunk)

	for {
		n, err := r.Read(chunk)
		if n > 0 {
			if !lease.Grow(int64(n)) {
				if lease.Held()+int64(n) > lease.Capacity() {
					return nil, fmt.Errorf(
						"%w: the state of the write needs more than %d bytes: raise --max-body-bytes-in-flight",
						workspace.ErrBudgetTooSmall,
						lease.Capacity(),
					)
				}

				return nil, fmt.Errorf("%w: no body budget for the state of the write", workspace.ErrBusy)
			}

			out.Write(chunk[:n])
		}

		if errors.Is(err, io.EOF) {
			return out.Bytes(), nil
		}

		if err != nil {
			return nil, fmt.Errorf("read the body: %w", err)
		}
	}
}
