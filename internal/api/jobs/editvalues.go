package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// editsPath is the path of the values of the edits of a job.
const editsPath = jobPath + "/edits"

const (
	baseGoneText = "The Git host does not have the base commit of the job, or the connection cannot see the " +
		"repository, so the server cannot show the old values. Check the connection, then start a new job."
	tooManyViewsText = "The namespace read the values of too many edits with this Git host connection. Wait one " +
		"minute, then retry the request."
)

// EditViewer shows the values of the edits of one job. *writebacksvc.Viewer
// implements it.
type EditViewer interface {
	// View checks the caller, writes the audit entry and returns the values. See
	// writebacksvc.Viewer.View for its errors.
	View(ctx context.Context, req *writebacksvc.ViewRequest) (writebacksvc.View, error)
}

type editsResponse struct {
	BaseCommit string              `json:"baseCommit"`
	Edits      []editValueResponse `json:"edits"`
}

// editValueResponse is one key of the edits. A missing before is a key that the
// file does not have at the base commit, or an encrypted value. A missing after
// is a delete.
type editValueResponse struct {
	Path   string          `json:"path"`
	Key    string          `json:"key"`
	Before json.RawMessage `json:"before,omitempty"`
	After  json.RawMessage `json:"after,omitempty"`
	Secret bool            `json:"secret,omitempty"`
}

// editsRoute is the row of the route that shows the edits of a job.
func (h *Handler) editsRoute() Route {
	return Route{
		// The caller needs one of the two actions, so the wrapper cannot check
		// them. The handler and the viewer each check them on the unit of the job.
		Method: http.MethodGet, Path: editsPath, Scope: ScopeAuthorized,
		Reads: []identity.Action{identity.ActionJobRead}, Actions: nil, Filters: nil,
		Writes:         writebacksvc.ViewActions(),
		IdempotencyKey: false, ETag: false, ServesDamaged: false, Resolve: h.resolveJob, Serve: h.getEdits,
	}
}

// getEdits answers GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/edits
// with the old and the new value of each key, so that nobody approves an edit
// that they cannot see. No cache keeps the answer.
func (h *Handler) getEdits(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	w.Header().Set("Cache-Control", "no-store")

	if h.refuseDamaged(ctx, w, t) {
		return
	}

	// Defense in depth: the viewer makes the same check. This check stays so that
	// a viewer with a wrong check cannot show a value.
	err := writebacksvc.AuthorizeView(ctx, h.authz, p, t.obj)
	if err != nil {
		h.recordRefusedView(r, p, t, err)
		h.writeError(ctx, w, err)

		return
	}

	view, err := h.edits.View(ctx, &writebacksvc.ViewRequest{
		Principal: p, Job: &t.job, Fence: t.ns.Fence(), Entry: h.viewEntry(r, p),
	})
	if err != nil {
		// The viewer checks the access limits of the unit too, so it can refuse a
		// caller that the check above allowed.
		if errors.Is(err, identity.ErrDenied) {
			h.recordRefusedView(r, p, t, err)
		}

		h.writeError(ctx, w, err)

		return
	}

	out := editsResponse{BaseCommit: view.BaseCommit, Edits: make([]editValueResponse, 0, len(view.Values))}
	for _, v := range view.Values {
		out.Edits = append(out.Edits, editValueResponse{
			Path: v.Path, Key: v.Key, Before: v.Before, After: v.After, Secret: v.Secret,
		})
	}

	h.writeJSON(ctx, w, http.StatusOK, out)
}

// recordRefusedView writes the audit entry of a caller that may not see the edits
// of the job of t.
func (h *Handler) recordRefusedView(r *http.Request, p identity.Principal, t *target, err error) {
	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action:       identity.ActionJobApprove,
		Object:       t.obj,
		Reason:       refusal.ReasonFor(err),
		ReasonWithin: nil,
		Window:       0,
	})
}

// viewEntry returns the audit entry of a view with the caller and the facts of
// the request. The viewer adds what the caller sees.
func (h *Handler) viewEntry(r *http.Request, p identity.Principal) audit.Entry {
	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))

	return audit.Entry{
		At: h.clock().UTC(), Namespace: "", Subject: p.Subject, IDPSubject: "", TokenID: p.TokenID, Action: "",
		Object: "", Version: "", ValuePath: "", ValueCount: nil, Changes: nil,
		SourceIP: facts.SourceIP(), UserAgent: facts.UserAgent(), Channel: facts.Channel(), Kind: "", Outcome: "",
		RequestID: facts.RequestID(), ObjectID: "", PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, Reason: "",
		PrincipalKind: string(p.Kind), JobID: p.JobID, Origin: nil,
	}
}

// editsPathOf returns the path of the values of the edits of j.
func editsPathOf(j *job.Job) string {
	return "/api/dustpan/v1/namespaces/" + url.PathEscape(j.Spec.Unit.Namespace().String()) + "/jobs/" +
		url.PathEscape(string(j.ID)) + "/edits"
}

// classifyView maps an error that only the view of the edits gives.
func classifyView(err error) (problem.Problem, bool) {
	if errors.Is(err, writebacksvc.ErrBaseGone) {
		return problem.RefusedText(baseGoneText, http.StatusConflict, errcode.JobBaseCommitGone), true
	}

	if errors.Is(err, writebacksvc.ErrTooManyViews) {
		return problem.RefusedText(tooManyViewsText, http.StatusTooManyRequests, errcode.JobTooManyEdits), true
	}

	return problem.Pass()
}
