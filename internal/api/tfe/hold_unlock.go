package tfe

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/holdcaller"
	"opendustpan.org/opendustpan/internal/api/holdername"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/workspace"
)

type holdReleaseFunc func(context.Context, *changehold.Release) error

// SetHoldRelease installs the authorized live-unit service before the handler
// starts serving. Without it a request naming jobs cannot release anything.
func (h *Handler) SetHoldRelease(service *changeholdsvc.AuthorizedService) {
	h.releaseHolds = nil
	if service != nil {
		h.releaseHolds = service.Release
	}
}

// Keep malformed input separate from policy refusals in the limiter.
// The route has already resolved the workspace ID before any body read.
func (h *Handler) recordHoldUnlockDenial(
	r *http.Request,
	p identity.Principal,
	obj identity.Object,
	code, reason string,
) {
	h.guard.RecordKeyed(
		r.Context(),
		r,
		p,
		refusal.Denial{
			Action:       identity.ActionUnitWriteForced,
			Object:       obj.WithUnitID(r.PathValue("id")),
			Reason:       reason,
			ReasonWithin: nil,
			Window:       0,
		}, refusal.KeyHint{Code: code, ByClient: false},
	)
}

func (h *Handler) forceReleaseHolds(
	w http.ResponseWriter,
	r *http.Request,
	p identity.Principal,
	obj identity.Object,
	attrs forceUnlockAttributes,
) {
	ctx := r.Context()
	if h.releaseHolds == nil || r.URL.RawQuery != "" || attrs.LockID != "" || attrs.LockHolder != "" {
		h.recordHoldUnlockDenial(r, p, obj, errcode.RequestBodyInvalid, "unsupported change hold release request")
		h.writeError(ctx, w, errInvalidBody)
		return
	}
	var in changehold.Release
	in.Principal = p
	in.Unit = obj.WithUnitID(r.PathValue("id"))
	in.Request = changehold.ReleaseRequest{Jobs: attrs.Jobs, Reason: attrs.Reason}
	in.By = forceUnlockEntry(r, p, in.Unit, attrs.Reason)
	ws, err := h.checkedHoldWorkspace(r, &in)
	if err != nil {
		h.writeHoldUnlockError(ctx, w, err)
		return
	}
	if !h.guardStateWrite(w, r, p, in.Unit, forceUnlockCheck()) {
		return
	}
	if err = h.releaseHolds(ctx, &in); err != nil {
		h.writeHoldUnlockError(ctx, w, err)
		return
	}
	// Only a read may follow a commit. Never return the old locked snapshot.
	current, err := h.workspaces.GetByID(ctx, ws.ID)
	if err != nil {
		h.writeError(ctx, w, err)
		return
	}
	if current.ID != ws.ID || current.Ref != ws.Ref || current.NamespaceID != ws.NamespaceID {
		h.writeClassError(ctx, w, hiddenNotFound())
		return
	}
	h.writeWorkspace(ctx, w, http.StatusOK, p, current)
}

func (h *Handler) checkedHoldWorkspace(r *http.Request, in *changehold.Release) (workspace.Workspace, error) {
	ctx := r.Context()
	var guard route.Guard
	guard.Refusals = h.guard
	err := guard.AuthorizeObject(ctx, r, in.Principal, in.Unit, route.Checks{
		Namespace: identity.NamespaceObject(in.Unit.Namespace()),
		Reads:     []identity.Action{identity.ActionUnitRead},
		Actions: []identity.Action{
			identity.ActionUnitWriteForced,
		},
		NotFound:      workspace.ErrNotFound,
		RequireAction: true,
	})
	if err != nil {
		return workspace.Workspace{}, err
	}
	if !holdcaller.Person(r, in.Principal, &in.By) {
		h.recordHoldUnlockDenial(
			r,
			in.Principal,
			in.Unit,
			errcode.AccessDenied,
			"only a person can release a change hold",
		)
		return workspace.Workspace{}, identity.ErrDenied
	}
	ws, err := h.workspaces.GetByID(ctx, workspace.ID(in.Unit.UnitID()))
	if err != nil {
		return workspace.Workspace{}, err
	}
	ns, err := h.namespaces.Get(ctx, in.Unit.Namespace())
	if err != nil {
		return workspace.Workspace{}, err
	}
	actual, err := unitObject(ws.Ref)
	if err != nil || ns.ID == "" || ns.ID != ws.NamespaceID || ns.Name != ws.Ref.Namespace ||
		actual.WithUnitID(ws.ID.String()) != in.Unit {
		h.recordHoldUnlockDenial(r, in.Principal, in.Unit, errcode.WorkspaceNotFound, "change hold target not found")
		return workspace.Workspace{}, workspace.ErrNotFound
	}
	// The release transaction checks forced-write switches against the
	// locked rows. Preserve the ordinary TFE allowance check before admission.
	if _, err = h.rules().Allowance(ctx, in.Principal, ws, in.Unit); err != nil {
		h.rules().RecordOverrideRefusal(ctx, r, in.Principal, in.Unit, err)
		return workspace.Workspace{}, err
	}
	in.Fence = ns.Fence()
	return ws, nil
}

func (h *Handler) writeHoldUnlockError(ctx context.Context, w http.ResponseWriter, err error) {
	var conflict errorClass
	switch {
	case isAbsence(err):
		h.writeClassError(ctx, w, hiddenNotFound())
		return
	case errors.Is(err, changehold.ErrNone):
		conflict = errorClass{
			status: http.StatusConflict, title: titleConflict, detail: changehold.ErrNone.Error(),
			code: errcode.ChangeHoldNone, args: nil,
		}
	case errors.Is(err, changehold.ErrChanged), errors.Is(err, changehold.ErrOpeningPending):
		conflict = errorClass{
			status: http.StatusConflict, title: titleConflict, detail: "Read the current holds again before release.",
			code: errcode.ChangeHoldChanged, args: nil,
		}
	case errors.Is(err, changehold.ErrJobRuns):
		conflict = errorClass{
			status: http.StatusConflict, title: titleConflict, detail: changehold.ErrJobRuns.Error(),
			code: errcode.ChangeHoldJobRuns, args: nil,
		}
	case errors.Is(err, changehold.ErrInUse), errors.Is(err, workspace.ErrLockedByOther):
		conflict = holdUseConflict(ctx, err)
	case errors.Is(err, workspace.ErrConcurrentModification):
		conflict = errorClass{
			status: http.StatusConflict, title: titleConflict, detail: workspace.ErrConcurrentModification.Error(),
			code: errcode.WorkspaceChangedConcurrently, args: nil,
		}
	case errors.Is(err, workspace.ErrClientEncrypted):
		conflict = errorClass{
			status: http.StatusConflict, title: titleConflict, detail: workspace.ErrClientEncrypted.Error(),
			code: errcode.WorkspaceClientEncrypted, args: nil,
		}
	default:
		h.writeError(ctx, w, err)
		return
	}
	h.writeClassError(ctx, w, conflict)
}

func holdUseConflict(ctx context.Context, err error) errorClass {
	holder, detail := holdername.Other, "uses the workspace."
	if claim, ok := errors.AsType[*changehold.ClaimInUseError](err); ok && claim != nil {
		holder = holdername.Name(ctx, claim.Principal, claim.Job)
		detail = "has a live apply claim. Wait for the claim to end."
	}
	if lock, ok := errors.AsType[*changehold.LockInUseError](err); ok && lock != nil {
		holder = holdername.Name(ctx, lock.Principal, lock.Job)
		detail = "holds the state lock. If the run stopped, force-unlock with a reason and no jobs first."
	}
	return errorClass{
		status: http.StatusConflict,
		title:  titleConflict,
		code:   errcode.ChangeHoldInUse,
		detail: fmt.Sprintf("%q %s", holder, detail),
		args:   []errcode.Value{errcode.Identifier("holder", holder)},
	}
}
