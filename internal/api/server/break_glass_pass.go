package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	denials "opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/gatepasssvc"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
)

// breakGlassPassPath issues a break-glass pass for the write that the decision
// record of the path refused.
const breakGlassPassPath = gateNamespaceBase + "/decision-records/{id}/break-glass"

// BreakGlassPasses issues the break-glass passes of the gates in error.
// *gatepasssvc.Service implements it.
type BreakGlassPasses interface {
	Issue(ctx context.Context, r *gatepasssvc.Request) (gate.BreakGlassPass, error)
}

// breakGlassPassRequest is the body of the issue of a pass.
//
// Contract: never remove or rename these fields.
type breakGlassPassRequest struct {
	Reason string `json:"reason"`
}

// breakGlassPassResponse is an issued pass. ID is the value of the request
// header X-Dustpan-Break-Glass-Pass of the next write.
//
// Contract: never remove or rename these fields.
type breakGlassPassResponse struct {
	ID        string `json:"id"`
	Record    string `json:"record"`
	Operation string `json:"operation"`
	ExpiresAt string `json:"expiresAt"`
}

// breakGlassPassRoutes returns the row that issues a break-glass pass. A
// handler with no pass service mounts none.
func (h *Handler) breakGlassPassRoutes() []Route {
	if h.breakGlassPasses == nil {
		return nil
	}

	action := identity.ActionNamespaceBreakGateError

	return []Route{
		authorizedRoute(http.MethodPost, breakGlassPassPath, []identity.Action{action}, resolveNamespacePath,
			h.auditGateRefusal(action, h.issueBreakGlassPass)),
	}
}

func breakGlassPassLabel() apidesc.Label {
	label := apidesc.Name("issueBreakGlassPass", tagGates).On(apidesc.KindNamespace).WithStatus(http.StatusCreated)

	return label.WithBodies(
		apidesc.Typed[breakGlassPassRequest]("IssueBreakGlassPassRequest"),
		apidesc.Typed[breakGlassPassResponse]("BreakGlassPass"),
	)
}

// issueBreakGlassPass serves POST
// /api/dustpan/v1/namespaces/{namespace}/decision-records/{id}/break-glass. The
// route table authorized namespace:break-gate-error on the namespace. Each
// refusal writes one audit entry.
func (h *Handler) issueBreakGlassPass(
	w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object,
) {
	ctx := h.withFreshness(r.Context())
	r = r.WithContext(ctx)

	// The pass is the proof of a person, so the step is always on: this check
	// reads no setting, and freshAuthEnabled cannot turn it off. Defense in
	// depth: the service refuses a request that is not fresh too; this check
	// stays so that the body of such a request is never read.
	if err := h.requireAlwaysFresh(r); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// Defense in depth: the service and the store check the ID too. This check
	// stays so that a path with any other text never reaches them.
	record, err := gate.ParseRecordID(r.PathValue("id"))
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	var in breakGlassPassRequest
	if err = decodeGateBody(w, r, &in); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// Defense in depth: the constructor of the pass checks the reason too. This
	// check stays so that a reason that is not one line of text never reaches
	// the service.
	if err = gate.CheckBreakGlassReason(in.Reason); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	pass, err := h.breakGlassPasses.Issue(ctx, &gatepasssvc.Request{
		Caller: p, Namespace: obj.Namespace(), Record: string(record), Reason: in.Reason, Fresh: true,
		Entry: callerEntry(r, p, identity.ActionNamespaceBreakGateError),
	})
	if err != nil {
		h.refuseBreakGlassPass(w, r, p, err)

		return
	}

	w.Header().Set("Cache-Control", "no-store")
	h.writeJSON(ctx, w, http.StatusCreated, breakGlassPassResponse{
		ID: pass.ID(), Record: string(pass.Record()), Operation: string(pass.Key().Kind),
		ExpiresAt: pass.ExpiresAt().Format(time.RFC3339),
	})
}

// refuseBreakGlassPass answers err. The refusal of a final gate of the
// installation is a denial of the action for it, so its audit entry names that
// action on the installation.
func (h *Handler) refuseBreakGlassPass(w http.ResponseWriter, r *http.Request, p identity.Principal, err error) {
	ctx := r.Context()

	if errors.Is(err, gatepasssvc.ErrNotFresh) {
		err = errFreshStepRequired
	}

	if errors.Is(err, gatepasssvc.ErrFinalDenied) {
		h.guard.Record(ctx, r, p, denials.Denial{
			Action: identity.ActionInstallationBreakGateError, Object: identity.ServerObject(),
			Reason: "a final gate of the installation is in error", ReasonWithin: nil, Window: 0,
		})
		noteGateRefusalAudited(ctx)
	}

	h.writeError(ctx, w, err)
}
