package runnerapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/api/holdername"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// The paths of the apply claim routes. They live under the runner protocol
// prefix, because the callers are runner jobs and the local wrapper, and
// the credential is the job token of the phase: a TFE-compatible request
// names its apply claim through the job token.
const (
	// PathWorkspaceClaims registers and lists the apply claims of one
	// workspace, by its stable workspace ID.
	PathWorkspaceClaims = "/runner/v1/workspaces/{id}/claims"
	// PathWorkspaceClaimRenew renews the lease of one claim of the local
	// wrapper, by its stable claim ID.
	PathWorkspaceClaimRenew = "/runner/v1/workspaces/{id}/claims/{claimID}/renew"
)

// maxClaimAddresses bounds the address set of one register call. A longer
// set is refused before it reaches the registry, so a forged request cannot
// grow memory with one call.
const maxClaimAddresses = 10_000

// maxClaimAddressLength bounds one address of a register call, in bytes.
const maxClaimAddressLength = 1_024

// claimRoutes returns the apply claim routes. They are registered only when
// the handler has a claim registry; a server without one answers 404 on
// both paths from the mux.
func (h *Handler) claimRoutes() []Route {
	if h.claims == nil {
		return nil
	}

	return []Route{
		{
			Method:  http.MethodPost,
			Path:    PathWorkspaceClaims,
			Scope:   ScopeJobToken,
			Actions: []identity.Action{identity.ActionUnitClaimRegister},
			Serve:   h.registerClaim,
		},
		{
			Method:  http.MethodGet,
			Path:    PathWorkspaceClaims,
			Scope:   ScopeJobToken,
			Actions: []identity.Action{identity.ActionUnitRead},
			Serve:   h.listClaims,
		},
		{
			Method:  http.MethodPost,
			Path:    PathWorkspaceClaimRenew,
			Scope:   ScopeJobToken,
			Actions: []identity.Action{identity.ActionUnitClaimRegister},
			Serve:   h.renewClaim,
		},
	}
}

// claimTarget is the workspace of a claims call: its stable ID, its unit
// object for authorization and token binding, and the fence of its
// namespace.
type claimTarget struct {
	id    workspace.ID
	unit  identity.Object
	fence namespace.Fence
	// deleted is the error of a soft-deleted workspace, or nil. The handler
	// answers it after the check of the action.
	deleted error
}

// errClaimJobMismatch reports a job token used for another job.
var errClaimJobMismatch = errors.New("the job token names another job")

// errClaimUnitMismatch reports a job token used on another unit.
var errClaimUnitMismatch = errors.New("the job token names another unit")

// errClaimTooLarge reports a register body whose address set is too large
// for one call: more than maxClaimAddresses addresses, or an address of
// more than maxClaimAddressLength bytes. It has its own error so the
// answer names the bound instead of reporting an empty set.
var errClaimTooLarge = errors.New("the claim address set is too large")

// claimRegisterRequest is the body of a register call. The server ignores a field
// that it does not know. A misspelled base or address set leaves the real field
// empty, and the registry refuses that. A misspelled replace reads as false, as a
// missing one does.
type claimRegisterRequest struct {
	// Base is the state version ID that the plan used.
	Base string `json:"base"`
	// Addresses is the address set of the plan.
	Addresses []string `json:"addresses"`
	// Replace reports that the plan holds a replace action.
	Replace bool `json:"replace,omitempty"`
	// JobID is the job that registers the claim, or empty for the local
	// wrapper, which acts as the person who signed in.
	JobID string `json:"jobID,omitempty"`
	// Trigger names what started the job, or empty.
	Trigger string `json:"trigger,omitempty"`
}

// claimResponse is one claim in an answer.
type claimResponse struct {
	ID          string `json:"id"`
	WorkspaceID string `json:"workspaceID"`
	Base        string `json:"base"`
	// NoState is set for a claim whose plan found a workspace with no state. Base
	// is then empty.
	NoState bool `json:"noState,omitempty"`
	// Addresses is empty for a claim of the whole workspace, which holds every
	// address.
	Addresses []string `json:"addresses"`
	Principal string   `json:"principal"`
	JobID     string   `json:"jobID,omitempty"`
	Trigger   string   `json:"trigger,omitempty"`
	State     string   `json:"state"`
	// Blocker is the accepted claim that refused this one, for a refused
	// claim only.
	Blocker string `json:"blockerID,omitempty"`
	// Overlap is the resource address that the blocker and this claim name,
	// for a refused claim only.
	Overlap string `json:"overlapAddress,omitempty"`
	// StrictCase is why this claim takes turns with every other claim of the
	// workspace: data-source, data-source-unproven or
	// whole-workspace.
	StrictCase string `json:"strictCase,omitempty"`
	// RefusalCase is the case for which the blocker and this claim take turns,
	// for a refused claim with no overlap address only.
	RefusalCase string `json:"refusalCase,omitempty"`
	// PlanID is the stored plan that the claim holds for. It is empty for a
	// claim of the local wrapper and for a plan that the server could not read.
	PlanID    string     `json:"planID,omitempty"`
	StartedAt time.Time  `json:"startedAt"`
	EndedAt   *time.Time `json:"endedAt,omitempty"`
	// LeaseEndsAt is when the lease of a claim with no job ends. A claim of a
	// job has none.
	LeaseEndsAt *time.Time `json:"leaseEndsAt,omitempty"`
	// RenewedAt is when the wrapper last renewed the lease. A claim that no
	// one renewed has none.
	RenewedAt *time.Time `json:"renewedAt,omitempty"`
}

// claimListResponse lists the claims of a workspace in accept order.
type claimListResponse struct {
	Claims []claimResponse `json:"claims"`
}

// registerClaim serves POST on the claims path: a runner job or the local
// wrapper registers its non-replace claim before the apply.
func (h *Handler) registerClaim(w http.ResponseWriter, r *http.Request, c *call) {
	ctx := r.Context()

	// The credential comes first: a caller with no valid credential learns
	// nothing about the workspace, not even whether it exists.
	caller, err := h.authenticateClaimCaller(ctx, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	var req claimRegisterRequest

	ignored, decodeErr := decodeRegisterBody(c.body, &req)
	if decodeErr != nil {
		h.refuseRegisterBody(r, &caller, decodeErr)
		h.writeError(ctx, w, decodeErr)

		return
	}

	target, err := h.claimWorkspace(ctx, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if bindErr := caller.bindList(target); bindErr != nil {
		h.recordClaimDenial(r, &caller, identity.ActionUnitClaimRegister, &target, reasonOtherUnit)
		h.writeError(ctx, w, bindErr)

		return
	}

	if authErr := h.authorizeClaim(r, &caller, identity.ActionUnitClaimRegister, &target); authErr != nil {
		h.writeError(ctx, w, authErr)

		return
	}

	h.noteIgnored(ctx, slog.String("workspace", string(target.id)), ignored)

	// The job comes after the action: a caller without the action learns
	// nothing about the workspace from a refusal of its job. The fence above is
	// older than the read of the job, so a restore after it refuses the claim by
	// the fence.
	if jobErr := h.checkClaimJob(r, &caller, &target, req.JobID); jobErr != nil {
		h.writeError(ctx, w, jobErr)

		return
	}

	claim, err := h.claims.Register(ctx, &workspace.RegisterClaimRequest{
		WorkspaceID: target.id,
		Base:        workspace.StateVersionID(req.Base),
		Addresses:   req.Addresses,
		Replace:     req.Replace,
		Principal:   caller.principal.Subject,
		JobID:       req.JobID,
		Trigger:     req.Trigger,
		ViaJobToken: caller.viaJobToken(),
		Audit:       h.claimEntry(r, target.fence.Namespace, caller.principal, target.unit),
	}, target.fence)
	if err != nil {
		h.recordJobDenial(r, &caller, &target, err)
		h.writeError(ctx, w, h.refusalAnswer(ctx, job.ID(req.JobID), err, target.fence))

		return
	}

	h.writeJSON(ctx, w, http.StatusCreated, newClaimResponse(claim, caller.nameOf(ctx, &claim)))
}

// checkRestoredClaim refuses the claim of a job that a restore ended or
// removed, and writes the denied entry. For an error of the job store it
// returns the error and writes no entry.
//
// Defense in depth: a restore ends each job token and each operation of such
// a job, so its token does not pass. This check stays so that a job that a
// restore ended or removed gets no claim, whatever base it names, also with a
// token that passed before the restore. It does not rely on the token or on
// the operation.
func (h *Handler) checkRestoredClaim(
	r *http.Request, caller *claimCaller, target *claimTarget, jobID string,
) error {
	err := h.afterRestore(r.Context(), jobID)
	if lateResult(err) {
		why := lateReason(err)

		h.refusals.RecordKeyed(r.Context(), r, caller.principal, refusal.Denial{
			Action: identity.ActionUnitClaimRegister, Object: target.unit,
			Reason: "claim refused: reason " + why + "; job " + caller.principal.JobID, ReasonWithin: nil, Window: 0,
		}, refusal.KeyHint{Code: why, ByClient: false})
	}

	return err
}

// checkClaimJob refuses the register call of a job token that names another job, of a
// job that a restore ended or removed, and of a job token whose job has no apply phase.
// It writes the denied entry. The restore comes before the phase, so the answer to a job
// that a restore removed says so.
func (h *Handler) checkClaimJob(r *http.Request, caller *claimCaller, target *claimTarget, jobID string) error {
	if err := caller.bindJob(jobID); err != nil {
		h.recordClaimDenial(r, caller, identity.ActionUnitClaimRegister, target, reasonOtherJob)

		return err
	}

	if err := h.checkRestoredClaim(r, caller, target, jobID); err != nil {
		return err
	}

	return h.checkApplyJob(r, caller, target)
}

// checkApplyJob refuses the register call of a job token whose job has no apply
// phase, and writes a denied entry for a denial. A claim reserves the resources of
// an apply, so the claim of a job that only plans would block the applies of other
// jobs. An access token passes.
//
// Defense in depth: the registry reads the job too. This check does not rely on
// it, so a registry with no reader of jobs opens no way.
func (h *Handler) checkApplyJob(r *http.Request, caller *claimCaller, target *claimTarget) error {
	if !caller.viaJobToken() {
		return nil
	}

	err := h.applyJobError(r.Context(), job.ID(caller.principal.JobID))
	h.recordJobDenial(r, caller, target, err)

	return err
}

// applyJobError returns nil for a job with an apply phase.
func (h *Handler) applyJobError(ctx context.Context, id job.ID) error {
	// Defense in depth: validateJobTokens refuses a configuration with a job token
	// issuer and no job reader. This check stays so that a handler with no reader
	// refuses the job. It does not rely on validateJobTokens.
	if h.jobs == nil {
		return fmt.Errorf("%w: the server has no job reader", identity.ErrDenied)
	}

	j, err := h.jobs.Get(ctx, id)
	if errors.Is(err, job.ErrNotFound) {
		return fmt.Errorf("%w: the job of the token does not exist", identity.ErrDenied)
	}

	if err != nil {
		return fmt.Errorf("read the job of the token: %w", err)
	}

	if !j.HasApplyPhase() {
		return workspace.ErrClaimNoApply
	}

	return nil
}

// Reasons of the denied entry of a call on the claims of a workspace.
const (
	reasonNoAction = "the caller may not do this action on the claims of the workspace"
	reasonNoApply  = "the job has no apply phase"
	reasonClaimJob = "the job of the token cannot register the claim"
	// reasonOtherJob is also for an access token, because it has no job.
	reasonOtherJob    = "the caller is not the job of the claim"
	reasonOtherUnit   = "the job token is for another workspace"
	reasonJobRenew    = "a job token renews no claim"
	reasonInvalidWait = "invalid-wait"
)

// recordJobDenial records a refusal caused by the caller's job or an invalid
// registration wait. It takes the scope from the caller and target, never the wait.
func (h *Handler) recordJobDenial(r *http.Request, caller *claimCaller, target *claimTarget, err error) {
	if errors.Is(err, workspace.ErrInvalidWait) {
		h.recordClaimDenial(r, caller, identity.ActionUnitClaimRegister, target, reasonInvalidWait)
		return
	}
	if !errors.Is(err, identity.ErrDenied) {
		return
	}

	reason := reasonClaimJob
	if errors.Is(err, workspace.ErrClaimNoApply) {
		reason = reasonNoApply
	}

	h.recordClaimDenial(r, caller, identity.ActionUnitClaimRegister, target, reason)
}

// Reasons of the denied entry of a register body that the handler refuses.
// The entry never holds text of the body.
const (
	reasonInvalidBody  = "invalid-body"
	reasonInvalidClaim = "invalid-claim"
)

// refuseRegisterBody writes the denied audit entry of a register body that
// decodeRegisterBody refuses: the authenticated principal, the action
// unit:claim-register, the server scope and the reason code. The workspace
// is not resolved yet, and the entry does not name it, so the entry tells
// nothing about the workspace. A body that is not the strict JSON object
// gets reasonInvalidBody; a body over the bounds gets reasonInvalidClaim.
func (h *Handler) refuseRegisterBody(r *http.Request, caller *claimCaller, err error) {
	reason := reasonInvalidClaim
	if errors.Is(err, errBadBody) {
		reason = reasonInvalidBody
	}

	h.refusals.RecordKeyed(r.Context(), r, caller.principal, refusal.Denial{
		Action: identity.ActionUnitClaimRegister, Object: identity.ServerObject(),
		Reason: reason, ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: reason, ByClient: false})
}

// renewClaim serves POST on the renew path: the local wrapper extends the
// lease of its claim. The guards run in this order: the credential (401), the
// workspace (404, 410), the action (404, as for a workspace that does not exist), then the claim of the principal
// (404) and its state (409). A job token is refused with the answer for a
// claim that is not known: the claim of a job has no lease and ends with its
// job.
func (h *Handler) renewClaim(w http.ResponseWriter, r *http.Request, _ *call) {
	ctx := r.Context()

	caller, err := h.authenticateClaimCaller(ctx, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	target, err := h.claimWorkspace(ctx, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// Defense in depth: the registry also refuses a claim of a job and a caller
	// with a job token. This check stays so that a job token never reaches the
	// registry on this route. The principal check of the store does not help
	// here: a job token has the subject of the person who started the job.
	if caller.viaJobToken() {
		h.recordClaimDenial(r, &caller, identity.ActionUnitClaimRegister, &target, reasonJobRenew)
		h.writeError(ctx, w, fmt.Errorf("%w: a job token renews no claim", workspace.ErrClaimNotFound))

		return
	}

	if authErr := h.authorizeClaim(r, &caller, identity.ActionUnitClaimRegister, &target); authErr != nil {
		h.writeError(ctx, w, authErr)

		return
	}

	claim, err := h.claims.Renew(ctx, target.id, r.PathValue("claimID"), &caller.principal, target.fence)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, newClaimResponse(claim, caller.nameOf(ctx, &claim)))
}

// decodeRegisterBody decodes a register body and bounds it: an oversize set
// and an oversize address are refused before they reach the registry, so a
// forged request cannot grow memory with one call. It returns the number of
// fields that the server ignored.
//
// Defense in depth: the registry and the stores check the same bounds. These
// checks stay so that the handler refuses a hostile body with its own
// message before it builds a request, and they do not rely on the other
// layers.
func decodeRegisterBody(raw []byte, req *claimRegisterRequest) (int, error) {
	// decodeBody refuses a duplicate member and a case alias, so a second
	// member can never clear the replacement flag.
	ignored, err := decodeBody(raw, req)
	if err != nil {
		return 0, err
	}

	if len(req.Addresses) > maxClaimAddresses {
		return 0, fmt.Errorf(
			"%w: the claim holds %d addresses, at most %d",
			errClaimTooLarge,
			len(req.Addresses),
			maxClaimAddresses,
		)
	}

	for _, a := range req.Addresses {
		if err := checkAddressText(a); err != nil {
			return 0, err
		}
	}

	return ignored, nil
}

// maxClaimAddressChars bounds one address of a register call, in characters.
const maxClaimAddressChars = 256

// checkAddressText refuses an address of more than maxClaimAddressChars
// characters, an address that is not valid UTF-8, and an address with a
// character that is not printable (a control, format, bidirectional or
// separator character). It does not change the address. The error text never
// holds the address.
//
// Defense in depth: the registry and the stores check the same rule. This
// check stays so that the handler refuses a hostile address with 422 before it
// builds a request, and it does not rely on the other layers.
func checkAddressText(a string) error {
	if len(a) > maxClaimAddressLength {
		return fmt.Errorf("%w: an address holds more than %d bytes", errClaimTooLarge, maxClaimAddressLength)
	}

	if !utf8.ValidString(a) {
		return fmt.Errorf("%w: an address is not valid UTF-8", errClaimTooLarge)
	}

	if utf8.RuneCountInString(a) > maxClaimAddressChars {
		return fmt.Errorf("%w: an address holds more than %d characters", errClaimTooLarge, maxClaimAddressChars)
	}

	for _, r := range a {
		if !unicode.IsPrint(r) {
			return fmt.Errorf("%w: an address holds a character that is not printable", errClaimTooLarge)
		}
	}

	return nil
}

// listClaims serves GET on the claims path: each claim with its state,
// base, address set, principal, job, start time and end time.
func (h *Handler) listClaims(w http.ResponseWriter, r *http.Request, _ *call) {
	ctx := r.Context()

	caller, err := h.authenticateClaimCaller(ctx, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	target, err := h.claimWorkspace(ctx, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if bindErr := caller.bindList(target); bindErr != nil {
		h.recordClaimDenial(r, &caller, identity.ActionUnitRead, &target, reasonOtherUnit)
		h.writeError(ctx, w, bindErr)

		return
	}

	wsID := target.id

	if authErr := h.authorizeClaim(r, &caller, identity.ActionUnitRead, &target); authErr != nil {
		h.writeError(ctx, w, authErr)

		return
	}

	claims, err := h.claims.List(ctx, wsID)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// A refused claim is the record of a job. A caller that may read the
	// workspace but may not read the job of a refused claim learns neither the
	// blocking claim nor its address: the list answers as a workspace that
	// does not exist, as a refused action does elsewhere on this route.
	for i := range claims {
		if claims[i].State != workspace.ClaimRefused {
			continue
		}

		if readErr := h.authorizeRefusedClaim(ctx, r, &caller, &claims[i], &target); readErr != nil {
			h.writeError(ctx, w, readErr)

			return
		}
	}

	out := claimListResponse{Claims: make([]claimResponse, 0, len(claims))}

	for i := range claims {
		out.Claims = append(out.Claims, newClaimResponse(claims[i], caller.nameOf(ctx, &claims[i])))
	}

	h.writeJSON(ctx, w, http.StatusOK, out)
}

// authorizeRefusedClaim checks the job read action on the job of the refused
// claim c, with the unit of the stored job as the object. A refused claim of
// the local wrapper has no job, and its object is the workspace. It fails
// closed: a handler with no job reader, a job that it cannot read and a job
// on another unit are denied as a claim that does not exist.
//
// Each denial writes an audit entry with the outcome denied, in the same call:
// the principal, the workspace and the action job:read. An append that fails is
// logged and counted by the recorder of refusals, and the read stays denied.
func (h *Handler) authorizeRefusedClaim(
	ctx context.Context, r *http.Request, caller *claimCaller, c *workspace.Claim, target *claimTarget,
) error {
	denied := func(why string) error {
		h.refusals.Record(ctx, r, caller.principal, refusal.Denial{
			Action: identity.ActionJobRead, Object: target.unit, ReasonWithin: nil, Window: 0,
			Reason: fmt.Sprintf("read of refused claim %s denied: %s", c.ID, why),
		})

		return fmt.Errorf("%w: the caller lacks %s on the job of a refused claim",
			workspace.ErrClaimNotFound, identity.ActionJobRead)
	}

	obj := target.unit

	if c.JobID != "" {
		// Defense in depth: the authorizer and the unit check below do not see a
		// job. This check stays so that a handler with no job reader denies the
		// read, and it does not rely on those layers.
		if h.jobs == nil {
			return denied("the server has no job reader")
		}

		j, err := h.jobs.Get(ctx, job.ID(c.JobID))
		if err != nil {
			h.logger.WarnContext(ctx, "read the job of a refused claim",
				slog.String("job", c.JobID), slog.String("error", err.Error()))

			return denied("the job cannot be read")
		}

		// Defense in depth: the registry stores the claim of a job only on the
		// unit of its job token. This check stays so that a claim row of
		// another unit names no job of that unit.
		if j.Spec.Unit.UnitID() != target.unit.UnitID() {
			return denied("the job is on another unit")
		}

		obj = j.Spec.Unit
	}

	err := h.authorizer.Authorize(ctx, caller.principal, identity.ActionJobRead, obj)
	if err == nil {
		return nil
	}

	if !errors.Is(err, identity.ErrDenied) {
		return fmt.Errorf("authorize %s: %w", identity.ActionJobRead, err)
	}

	return denied("the policy denies job:read")
}

// claimWorkspace resolves the workspace of a claims call: its stable ID from
// the path, its unit object for authorization and token binding, and the
// fence of its namespace.
func (h *Handler) claimWorkspace(
	ctx context.Context, r *http.Request,
) (claimTarget, error) {
	wsID := workspace.ID(r.PathValue("id"))

	if wsID == "" {
		return claimTarget{}, fmt.Errorf(
			"%w: no workspace ID",
			workspace.ErrClaimNotFound,
		)
	}

	// A soft-deleted workspace comes back with its reference and an error that
	// matches ErrClaimDeleted. The caller checks the right of its own caller
	// first and answers 410 after that, so that a caller without the right gets
	// the same 404 for a deleted and for a missing workspace.
	got, err := h.claims.Workspace(ctx, wsID)

	var deletedErr error

	switch {
	case errors.Is(err, workspace.ErrClaimDeleted):
		deletedErr = err
	case err != nil:
		return claimTarget{}, err
	default:
	}

	unit, err := identity.UnitObject("opentofu", got.Ref.Namespace, got.Ref.Name.String())
	if err != nil {
		return claimTarget{}, fmt.Errorf("unit of workspace %s: %w", wsID, err)
	}

	// The object names the stable ID of the workspace, so a grant by ID and
	// the binding of a job token compare the same value.
	unit = unit.WithUnitID(string(got.ID))

	ns, err := h.namespaces.Get(ctx, got.Ref.Namespace)
	if err != nil {
		return claimTarget{}, fmt.Errorf(
			"%w: namespace of workspace %s",
			workspace.ErrClaimNotFound,
			wsID,
		)
	}

	return claimTarget{id: wsID, unit: unit, fence: ns.Fence(), deleted: deletedErr}, nil
}

// claimCaller is a caller whose credential the handler authenticated.
type claimCaller struct {
	principal identity.Principal
	// tokenUnit is the unit that a job token names. It is zero for an
	// access token.
	tokenUnit identity.Object
}

// viaJobToken reports whether the caller has a job token. It reads the marks of
// the principal and not the form of the header, so no other form of the header
// makes a person of a job token.
func (c claimCaller) viaJobToken() bool { return c.principal.ClaimsJob() }

// authenticateClaimCaller authenticates the credential of a claims call and
// nothing else: it reads no workspace. A bearer secret goes to the job token
// service. A token secret goes to the access token authenticator, for the
// local wrapper, which acts as the person who signed in and registers no job
// ID.
func (h *Handler) authenticateClaimCaller(ctx context.Context, r *http.Request) (claimCaller, error) {
	raw := r.Header.Get("Authorization")

	if secret, ok := strings.CutPrefix(raw, "Bearer "); ok && secret != "" {
		return h.authenticateJobToken(ctx, r, secret)
	}

	if secret, ok := strings.CutPrefix(raw, "token "); ok && secret != "" {
		if h.authenticator == nil {
			return claimCaller{}, fmt.Errorf(
				"%w: the server has no access token authenticator",
				identity.ErrUnauthenticated,
			)
		}

		principal, err := h.authenticator.AuthenticateToken(ctx, secret)
		if err != nil {
			return claimCaller{}, err
		}

		// Defense in depth: viaJobToken binds each principal with a mark of a
		// job token to its job and unit, and the registry refuses such a
		// principal too. This check stays so that a job token has one form on
		// the claims routes, and it does not rely on them.
		if principal.ClaimsJob() {
			err := fmt.Errorf("%w: %w", identity.ErrUnauthenticated, errJobTokenForm)
			h.recordClaimTokenRefusal(ctx, r, err)

			return claimCaller{}, err
		}

		markVerified(ctx)

		return claimCaller{principal: principal, tokenUnit: identity.Object{}}, nil
	}

	return claimCaller{}, fmt.Errorf(
		"%w: the request names no bearer job token or access token",
		identity.ErrUnauthenticated,
	)
}

// authenticateJobToken authenticates a bearer job token. The token service
// binds the token to its job and its apply claim: the token of an ended
// claim is refused.
func (h *Handler) authenticateJobToken(
	ctx context.Context, r *http.Request, secret string,
) (claimCaller, error) {
	if h.tokens == nil {
		err := fmt.Errorf("%w: the server issues no job tokens", identity.ErrUnauthenticated)
		h.recordClaimTokenRefusal(ctx, r, err)

		return claimCaller{}, err
	}

	principal, tokenUnit, err := h.tokens.Authenticate(ctx, secret)
	if err != nil {
		h.recordClaimTokenRefusal(ctx, r, err)

		return claimCaller{}, err
	}

	// Defense in depth: the token service sets both marks of a job token. This
	// check stays so that a principal with no mark never acts as a person here.
	if !principal.ClaimsJob() {
		err := fmt.Errorf("%w: the job token gives no job", identity.ErrUnauthenticated)
		h.recordClaimTokenRefusal(ctx, r, err)

		return claimCaller{}, err
	}

	markVerified(ctx)

	return claimCaller{principal: principal, tokenUnit: tokenUnit}, nil
}

// bindList checks the caller of a list call against the workspace: a job
// token must name the stable ID of the workspace, and a token of another
// workspace answers as a workspace that does not exist.
//
// Defense in depth: the token service binds the token to its job and unit.
// This check stays so that a new caller cannot use a token on another
// workspace, and it does not rely on the other layers.
func (c claimCaller) bindList(target claimTarget) error {
	if c.viaJobToken() && c.tokenUnit.UnitID() != string(target.id) {
		return fmt.Errorf("%w: %w", workspace.ErrClaimNotFound, errClaimUnitMismatch)
	}

	return nil
}

// bindJob checks the job of a register call against the caller. A job token
// must name its own job: an empty or another job is refused, so no claim is
// stored without a job that ends it. An access token registers no job claim.
// The caller has passed bindList and the check of the action first.
//
// Defense in depth: the token service binds the token to its job and unit,
// and the registry refuses a job-token claim with no job. These checks stay
// so that a new caller cannot use a token on another job, and they do not rely
// on the other layers.
func (c claimCaller) bindJob(jobID string) error {
	if !c.viaJobToken() {
		if jobID != "" {
			return fmt.Errorf("%w: an access token registers no job claim", errClaimJobMismatch)
		}

		return nil
	}

	if jobID == "" || c.principal.JobID != jobID {
		return fmt.Errorf("%w: the token names job %q", errClaimJobMismatch, c.principal.JobID)
	}

	return nil
}

// authorizeClaim checks that the caller may do action on the unit of the
// target, and then answers for a soft-deleted workspace. A caller that lacks the
// action gets the answer for a workspace that does not exist (404), whether the
// workspace is missing, deleted or live: a 403 would tell a caller with a valid
// credential that the workspace exists, and a 410 would tell it that the
// workspace existed. Only a caller with the action learns that the workspace is
// gone (410). A failure of the authorizer is not a denial and is not hidden.
func (h *Handler) authorizeClaim(
	r *http.Request, caller *claimCaller, action identity.Action, target *claimTarget,
) error {
	err := h.authorizer.Authorize(r.Context(), caller.principal, action, target.unit)

	switch {
	case errors.Is(err, identity.ErrDenied):
		h.recordClaimDenial(r, caller, action, target, reasonNoAction)

		return fmt.Errorf("%w: the caller lacks %s on the workspace", workspace.ErrClaimNotFound, action)
	case err != nil:
		return fmt.Errorf("authorize %s: %w", action, err)
	default:
		return target.deleted
	}
}

// recordClaimDenial writes the denied entry, with reason, of a caller that may not do
// action on the workspace. The limiter of the recorder holds repeated entries of one reason, so
// that a refusal never hides one with another cause. The entry never changes the answer: the
// recorder logs and counts a failure.
func (h *Handler) recordClaimDenial(
	r *http.Request, caller *claimCaller, action identity.Action, target *claimTarget, reason string,
) {
	if h.refusals == nil {
		return
	}

	h.refusals.RecordKeyed(r.Context(), r, caller.principal, refusal.Denial{
		Action: action, Object: target.unit, Reason: reason, ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: reason, ByClient: false})
}

// nameOf returns the principal of claim as the caller may see it. A caller with
// a job token gets the job of the claim and never the name of a person.
//
// Defense in depth: WithCaller hides the name from each principal with a mark of a
// job token too. This check does not rely on it.
func (c claimCaller) nameOf(ctx context.Context, claim *workspace.Claim) string {
	if !c.viaJobToken() {
		ctx = holdername.WithCaller(ctx, c.principal)
	}

	return holdername.Name(ctx, claim.Principal, claim.JobID)
}

// newClaimResponse renders a stored claim for the wire, with principal as the
// name of who registered it.
func newClaimResponse(claim workspace.Claim, principal string) claimResponse {
	out := claimResponse{
		ID:          claim.ID,
		WorkspaceID: string(claim.WorkspaceID),
		Base:        string(claim.Base),
		NoState:     claim.NoState,
		Addresses:   append([]string{}, claim.Addresses...),
		Principal:   principal,
		JobID:       claim.JobID,
		Trigger:     claim.Trigger,
		State:       string(claim.State),
		Blocker:     claim.BlockerID,
		Overlap:     claim.OverlapAddress,
		StrictCase:  string(claim.StrictCase),
		RefusalCase: string(claim.RefusalCase),
		PlanID:      claim.PlanID,
		StartedAt:   claim.StartedAt,
		EndedAt:     nil,
		LeaseEndsAt: nil,
		RenewedAt:   nil,
	}

	if !claim.EndedAt.IsZero() {
		ended := claim.EndedAt

		out.EndedAt = &ended
	}

	if !claim.LeaseEndsAt.IsZero() {
		lease := claim.LeaseEndsAt

		out.LeaseEndsAt = &lease
	}

	if !claim.RenewedAt.IsZero() {
		renewed := claim.RenewedAt

		out.RenewedAt = &renewed
	}

	return out
}

// refusalAnswer returns the error that a register call answers for the
// register error err. A refused claim of a runner job ends that job: the job
// read shows blocked with the blocking claim. A block that fails answers its
// error, not the refusal: the job token stays live, so the runner retries,
// and the retry gets the stored refusal and blocks the job.
func (h *Handler) refusalAnswer(ctx context.Context, id job.ID, err error, fence namespace.Fence) error {
	if errors.Is(err, workspace.ErrInvalidWait) {
		return workspace.ErrClaimInvalid
	}

	overlap, ok := errors.AsType[*workspace.OverlapError](err)
	if !ok || overlap.Refused.State != workspace.ClaimRefused {
		return err
	}

	if blockErr := h.blockJob(ctx, id, overlap, fence); blockErr != nil {
		return blockErr
	}

	return err
}

// blockJob moves the job of a refused claim to blocked, with the blocking
// claim and the overlapping address or the strict case. A claim of the local wrapper has no job,
// so nothing is blocked. It fails closed: a handler with no job blocker and a
// job read or write error return an error, and the job is not blocked.
func (h *Handler) blockJob(
	ctx context.Context, id job.ID, overlap *workspace.OverlapError, fence namespace.Fence,
) error {
	if id == "" {
		return nil
	}

	// Defense in depth: the server does not start with claims and a claimer
	// that cannot block. This check stays so that a handler built another way
	// answers an error instead of a refusal that leaves the job token live.
	if h.jobBlocker == nil {
		h.logger.WarnContext(ctx, "the server has no job blocker, so the job of a refused claim is not blocked",
			slog.String("job", string(id)), slog.String("blocker", overlap.Blocker))

		return fmt.Errorf("block job %s: %w", id, errNoJobBlocker)
	}

	var err error
	if overlap.Address == "" {
		err = h.jobBlocker.BlockForCase(ctx, id, overlap.Blocker, string(overlap.Case), fence)
	} else {
		err = h.jobBlocker.Block(ctx, id, overlap.Blocker, overlap.Address, fence)
	}

	if err != nil {
		h.logger.WarnContext(ctx, "block the job of a refused claim",
			slog.String("job", string(id)), slog.String("error", err.Error()))

		return fmt.Errorf("block job %s: %w", id, err)
	}

	return nil
}

// errNoJobBlocker is the error of a handler that keeps claims and has no job
// blocker.
var errNoJobBlocker = errors.New("the server has no job blocker")

// claimEntry returns the audit entry of an accepted claim: who registered it
// and on which unit. The registry sets the time, the claim ID and the job ID.
// The entry holds IDs and names, never a token.
func (h *Handler) claimEntry(
	r *http.Request, ns namespace.Name, principal identity.Principal, unit identity.Object,
) audit.Entry {
	e := h.entry(r, ns, principal.Subject, runner.AuditRule{
		Action: identity.ActionUnitClaimRegister, Kind: audit.KindChange,
	}, h.now())
	e.Object = unit.String()
	e.TokenID = principal.TokenID

	return e
}

// actionClaimTokenRefused is the action of the audit entry of a job token that
// the claims routes refuse.
const actionClaimTokenRefused identity.Action = "runner.claim.token-refused"

// The reasons of the audit entry of a refused job token. Each is a fixed text,
// so no token text, job or unit name enters an entry.
const (
	// claimTokenEnded is a job token that the server does not know, or whose
	// claim, job, expiry or starter ended. A takeover is one such case.
	claimTokenEnded = "job-token-ended"
	// claimTokenInvalid is a refusal that is not an ended token: a value that
	// is not a job token, or a record that is not valid.
	claimTokenInvalid = "job-token-invalid"
	// claimTokenForm is a job token that the request sends as an access token.
	claimTokenForm = "job-token-wrong-form"
)

// errJobTokenForm reports a job token in the form of an access token.
var errJobTokenForm = errors.New("send a job token as a bearer token")

// recordClaimTokenRefusal writes the entry of a job token that the claims
// routes refused. The refusal comes from the token service, which gives no
// namespace for a token that it refuses, and a forged or taken-over token has
// no row. So the entry lands in the installation scope, with the subject
// unverifiedSubject. The limiter holds one entry for each client network and
// reason in a window, so a flood of forged tokens cannot fill the audit log.
// An error that is not a refusal of the token (a store failure) writes no
// entry: the caller answers it as a server fault. The entry never changes the
// answer: it is best effort, and the recorder logs and counts a failure.
//
// Defense in depth: the token service refuses the token and the route answers
// 401 without this entry. This record does not rely on either, so a new claims
// route that authenticates through authenticateJobToken cannot refuse a token
// without a record.
func (h *Handler) recordClaimTokenRefusal(ctx context.Context, r *http.Request, err error) {
	if !errors.Is(err, identity.ErrUnauthenticated) || h.refusals == nil {
		return
	}

	var code string

	switch {
	case errors.Is(err, identity.ErrJobTokenEnded):
		code = claimTokenEnded
	case errors.Is(err, errJobTokenForm):
		code = claimTokenForm
	default:
		code = claimTokenInvalid
	}

	h.refusals.RecordKeyed(ctx, r, identity.Principal{
		Subject: unverifiedSubject, DisplayName: "", Admin: false, TokenID: "", TokenExpiresAt: time.Time{},
		TemporaryAdministrator: false, TemporaryExpiresAt: time.Time{}, Kind: "", Credential: "", JobID: "",
	}, refusal.Denial{
		Action: actionClaimTokenRefused, Object: identity.ServerObject(), ReasonWithin: nil, Window: 0,
		Reason: "job token refused on the claims routes: " + code,
	}, refusal.KeyHint{Code: code, ByClient: true})
}
