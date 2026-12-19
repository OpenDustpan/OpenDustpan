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

	"opendustpan.org/opendustpan/internal/api/stategate"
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
	// publishes. Any other token passes no job.
	ctx = workspace.WithJob(ctx, c.principal.JobTokenID())

	sum, err := contentMD5(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	in := workspace.StreamInput{
		Holder: c.principal.Subject,
		LockID: r.URL.Query().Get("ID"),
		MD5:    sum,
		// An unlocked write sets the version that the gates read, below.
		ExpectCurrent: nil,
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

	body, expect, ok := h.writeBody(ctx, w, r, c, ws)
	if !ok {
		return
	}

	in.ExpectCurrent = expect

	auth := workspace.StreamAuthority{Allow: allow, Record: h.recordOverride(r, c.principal, obj)}

	_, err = h.ws.WriteState(ctx, ws.ID, in, auth, body)
	if err != nil {
		h.rules().RecordOverrideRefusal(ctx, r, c.principal, obj, err)
		h.writeStateRefusal(ctx, w, c, err)

		return
	}

	w.WriteHeader(http.StatusOK)
}

// writeBody returns the body that a POST writes and the current version that
// the write expects, or false when the answer is written. A write under a
// lock that the caller holds met the gates at that lock, a forced write too,
// so its body streams and it expects no version. Each other write met no gate
// at a lock, so the gates run here, before the transaction.
func (h *Handler) writeBody(
	ctx context.Context, w http.ResponseWriter, r *http.Request, c call, ws workspace.Workspace,
) (io.Reader, *workspace.StateVersionID, bool) {
	if holdsNamedLock(ws, r.URL.Query().Get("ID"), c.principal.Subject) {
		return r.Body, nil, true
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

	plain, state, stateErr := h.readWriteState(ctx, w, r, ws.ID)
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

// StateReadTimeout is the longest time that the server reads the body of a
// state version that meets the gates. The read is part of the gate decision,
// so a client that sends slowly cannot hold the decision open.
const StateReadTimeout = 30 * time.Second

// readWriteState reads the body of a write that meets the gates, at most the
// size of one state version and for at most StateReadTimeout, and the change
// that it makes in the state of the workspace id. It returns the error of the
// read when the body or the change cannot be read: the guard then refuses
// the write. A body or a state above a limit gives an error that wraps
// gate.ErrLimit. A state in the encryption envelope of the client gives the
// change of a client-encrypted state, with no resource data.
func (h *Handler) readWriteState(
	ctx context.Context, w http.ResponseWriter, r *http.Request, id workspace.ID,
) ([]byte, *gate.StateChange, error) {
	limit := h.ws.MaxStateBytes()

	// A server that cannot set the deadline of the read keeps its own read
	// timeout; the size bound below holds either way. Any other error of the
	// deadline refuses the write: fail closed.
	err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(StateReadTimeout))
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		return nil, nil, fmt.Errorf("set the deadline of the read of the state: %w", err)
	}

	var plain []byte

	plain, err = io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read the state of the write: %w", err)
	}

	if int64(len(plain)) > limit {
		return nil, nil, fmt.Errorf("%w: the state of the write is above %d bytes", gate.ErrLimit, limit)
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
func (h *Handler) writeStateRefusal(ctx context.Context, w http.ResponseWriter, c call, refusal error) {
	switch {
	case errors.Is(refusal, workspace.ErrLocked), errors.Is(refusal, workspace.ErrLockedByOther):
		h.writeHeld(ctx, w, c, refusal)
	case errors.Is(refusal, workspace.ErrLockMismatch):
		h.writeHeldOrConflict(ctx, w, c, refusal)
	default:
		h.writeError(ctx, w, refusal)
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
