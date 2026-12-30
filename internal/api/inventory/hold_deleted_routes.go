package inventory

import (
	"fmt"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// HoldAPIWithDeleted registers the single pair of ADR 474 routes instead
// of HoldAPI. A deletion is selected explicitly, never by a live miss.
func (h *Handler) HoldAPIWithDeleted(
	store changeholdsvc.PreviewStore,
	log audit.Store,
	service HoldReleaseService,
	deleted *changeholdsvc.DeletedService,
) (*Handler, error) {
	if store == nil || log == nil || service == nil || deleted == nil || h.deleted == nil {
		return nil, fmt.Errorf("%w: live and deleted change holds", ErrMissingDependency)
	}
	h.registerHold(
		http.MethodGet,
		holdPath,
		selectHoldSteps(h.holdPreviewSteps(store, log), h.deletedHoldPreviewSteps(deleted)),
	)
	h.registerHold(
		http.MethodPost,
		holdPath+"/release",
		selectHoldSteps(h.holdReleaseSteps(service), h.deletedHoldReleaseSteps(deleted)),
	)
	return h, nil
}

// Select once during resolution. An invalid query also goes through the
// strict deleted resolver so partial parsing cannot select a live write.
func selectHoldSteps(live route.Steps[holdTarget], deleted route.Steps[deletedHoldTarget]) route.Steps[holdTarget] {
	return route.Steps[holdTarget]{
		Scope: live.Scope, Actions: live.Actions,
		Resolve: func(w http.ResponseWriter, r *http.Request) (holdTarget, error) {
			query := queryOf(r)
			if query.Err() == nil && len(query.Except()) == 0 {
				return live.Resolve(w, r)
			}
			selected, err := deleted.Resolve(w, r)
			target := selected.holdTarget
			target.deletedAt = &selected.at
			return target, err
		},
		Authorize: func(r *http.Request, p identity.Principal, t holdTarget) error {
			if at := t.deletedAt; at != nil {
				return deleted.Authorize(r, p, deletedHoldTarget{holdTarget: t, at: *at})
			}
			return live.Authorize(r, p, t)
		},
		Serve: func(w http.ResponseWriter, r *http.Request, p identity.Principal, t holdTarget) {
			if at := t.deletedAt; at != nil {
				deleted.Serve(w, r, p, deletedHoldTarget{holdTarget: t, at: *at})
				return
			}
			live.Serve(w, r, p, t)
		},
	}
}

func holdDeletionParam() apidesc.QueryParam {
	return apidesc.StringParam(
		"deletedAt",
		"For a deleted unit, send its exact UTC deletion time from deleted inventory. Omit for a live unit.",
	)
}

func holdPreviewLabel() apidesc.Label {
	return apidesc.Name("previewUnitChangeHolds", tagUnits).On(apidesc.KindUnit).WithQuery(holdDeletionParam()).
		WithBodies(apidesc.NoBody, apidesc.Typed[releasePreview]("UnitChangeHoldPreview", apidesc.Named[previewOpening]("ChangeHoldOpening")))
}

func holdReleaseLabel() apidesc.Label {
	return apidesc.Name("releaseUnitChangeHolds", tagUnits).On(apidesc.KindUnit).WithQuery(holdDeletionParam()).
		WithKey().WithStatus(http.StatusNoContent).
		WithBodies(apidesc.Typed[holdReleaseBody]("ReleaseUnitChangeHoldsRequest"), apidesc.NoBody)
}
