package inventory

import (
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/internal/changeholdsvc"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
)

type previewOpening struct {
	Job      string              `json:"job"`
	Reason   changehold.OpenCode `json:"reason"`
	OpenedAt time.Time           `json:"openedAt"`
}

type releasePreview struct {
	DeletedAt string           `json:"deletedAt,omitempty"`
	Namespace string           `json:"namespace"`
	UnitID    string           `json:"unit"`
	Holds     []previewOpening `json:"changeHolds"`
}

// HoldPreviewHandler builds the read for a person preparing to release
// holds. It registers no route. Ordinary inventory reads omit job IDs.
func (h *Handler) HoldPreviewHandler(store changeholdsvc.PreviewStore, log audit.Store) http.HandlerFunc {
	return route.Enforce(h.kit(), HoldReleaseErrors(h.logger).Write, h.holdPreviewSteps(store, log))
}

func (h *Handler) holdPreviewSteps(store changeholdsvc.PreviewStore, log audit.Store) route.Steps[holdTarget] {
	guard := changeholdsvc.ReleaseGuard{Authorizer: h.authz, Audit: log}
	writer := HoldReleaseErrors(h.logger)
	return route.Steps[holdTarget]{
		Scope: route.ScopeAuthorized,
		Actions: []identity.Action{
			identity.ActionNamespaceRead,
			identity.ActionUnitRead,
			identity.ActionUnitWriteForced,
			identity.ActionJobRead,
		},
		Resolve:   h.resolveHoldRelease,
		Authorize: h.authorizeHoldPreview,
		Serve: func(w http.ResponseWriter, r *http.Request, p identity.Principal, target holdTarget) {
			ctx := r.Context()
			var in changehold.Release
			in.Unit, in.Fence, in.Principal = target.obj, target.fence, p
			facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))
			in.By.SourceIP, in.By.UserAgent = facts.SourceIP(), facts.UserAgent()
			in.By.RequestID, in.By.Channel = facts.RequestID(), facts.Channel()
			rows, err := guard.Preview(ctx, store, target.owner, &in)
			if err != nil {
				writer.Write(ctx, w, err)
				return
			}
			h.writeHoldPreview(w, r, &in, rows, "")
		},
	}
}

func (h *Handler) authorizeHoldPreview(r *http.Request, p identity.Principal, target holdTarget) error {
	if err := h.authorizeHoldRelease(r, p, target); err != nil {
		return err
	}
	return h.authorizeHoldJobs(r, p, target)
}

func (h *Handler) authorizeHoldJobs(r *http.Request, p identity.Principal, target holdTarget) error {
	return h.kit().AuthorizeUnit(r.Context(), r, p, target.obj, route.Checks{
		Namespace: identity.NamespaceObject(target.fence.Namespace), Reads: []identity.Action{identity.ActionJobRead},
		Actions: nil, NotFound: coreinventory.ErrUnitNotFound, RequireAction: false,
	})
}

func (h *Handler) writeHoldPreview(
	w http.ResponseWriter,
	r *http.Request,
	in *changehold.Release,
	rows []changeholdsvc.ReleaseOpening,
	deletedAt string,
) {
	body := releasePreview{
		DeletedAt: deletedAt,
		Namespace: in.Fence.Namespace.String(),
		UnitID:    in.Unit.UnitID(),
		Holds:     make([]previewOpening, len(rows)),
	}
	for i, row := range rows {
		body.Holds[i] = previewOpening{Job: row.Job, Reason: row.Reason, OpenedAt: row.OpenedAt.UTC()}
	}
	w.Header().Set("Cache-Control", "no-store")
	h.writeJSON(r.Context(), w, http.StatusOK, body)
}
