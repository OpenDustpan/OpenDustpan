package jobs

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

// maxStartApplyBody bounds the body of the start of an apply: one record ID.
const maxStartApplyBody = 4 << 10

// applyStartsPath is the path of the start of an apply after a warn.
const applyStartsPath = jobPath + "/apply-starts"

// reasonPersonNeeded is the reason of the audit entry of a start by a program.
const reasonPersonNeeded = "only a person can start an apply after a warn"

// startApplyBody is the body of the request that starts the apply of a job after
// a warn. A field that is not in this type fails the request.
type startApplyBody struct {
	// Decision is the ID of the decision record that the person read. A job with
	// another decision refuses the start.
	Decision string `json:"decision"`
}

// startApply answers POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/apply-starts
// with the job after the start. The route wrapper allowed job:read. The job
// service checks it again, the start action of the job, the person, the state
// and the decision.
func (h *Handler) startApply(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	if h.refuseDamaged(ctx, w, t) {
		return
	}

	if len(apidesc.HeaderValues(r, idempotencyHeader)) > 0 {
		h.writeError(ctx, w, fmt.Errorf("%w: this route takes no Idempotency-Key", idempotency.ErrInvalidKey))

		return
	}

	var body startApplyBody

	if err := textbody.Decode(w, r, maxStartApplyBody, &body); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// Defense in depth: the job service parses the ID again. This check stays so
	// that text of a client never reaches an error of the service.
	record, err := gate.ParseRecordID(body.Decision)
	if err != nil {
		h.writeError(ctx, w, fmt.Errorf("%w: decision is not the ID of a decision record", errUnprocessable))

		return
	}

	// No client gives the agent or the authentication: the server sets them.
	actor := job.Actor{Principal: p, Agent: "", Mode: "", ConfirmAuth: "", AuthAt: time.Time{}}

	j, err := h.starter.StartAfterWarn(ctx, actor, t.job.ID, record)
	if err != nil {
		h.recordStartApplyRefusal(r, p, t, err)
		h.writeError(ctx, w, wrongState(err))

		return
	}

	// Defense in depth: the service starts the job of the path. This check stays
	// so that a job of another namespace never answers under this one, whatever a
	// port of the service gives back.
	if j.ID != t.job.ID || j.Spec.Unit.Namespace() != t.ns.Name {
		h.writeError(ctx, w, errOtherNamespace)

		return
	}

	setETag(w, &j)
	h.answerStartedJob(ctx, w, http.StatusCreated, &j)
}

// recordStartApplyRefusal writes one audit entry for a refusal of the start that
// is a decision of security. The entry names the start action of the job on the
// unit that the route found, whatever the error names.
func (h *Handler) recordStartApplyRefusal(r *http.Request, p identity.Principal, t *target, err error) {
	reason, ok := approvalRefusalReason(err)
	if errors.Is(err, job.ErrPersonNeeded) {
		reason, ok = reasonPersonNeeded, true
	}

	action, actionErr := job.ConfirmAction(&t.job)
	if !ok || actionErr != nil {
		return
	}

	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action: action, Object: t.obj, Reason: reason, ReasonWithin: nil, Window: 0,
	})
}
