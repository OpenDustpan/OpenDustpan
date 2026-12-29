package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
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

// errStartResult reports a store that passed another result than the stored job for
// the answer.
var errStartResult = errors.New("the store passed no stored job for the answer")

// errNoKeyRecords is the refusal of a key on a server that keeps no answers.
var errNoKeyRecords = problem.BadRequest(errcode.RequestIdempotencyKeyUnavailable,
	"the server keeps no Idempotency-Key records: send the request without the header")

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

	// The store makes the answer in the transaction of the start, so the
	// handler reads the other parts of the answer before it.
	answer := h.applyStartAnswer(ctx, t)

	if h.idem == nil {
		if idempotent.Present(r) {
			h.writeError(ctx, w, errNoKeyRecords)

			return
		}

		h.serveApplyStart(w, r, p, t, answer)

		return
	}

	err := h.idem.Handle(w, r, idempotent.Call{
		Principal: p.Subject, Required: false, SecretAnswer: nil,
		Build: func(result any) (idempotency.Answer, error) {
			stored, ok := result.(job.Job)
			if !ok {
				return idempotency.Answer{}, errStartResult
			}

			return answer(&stored)
		},
		Serve: func(w http.ResponseWriter, r *http.Request) { h.serveApplyStart(w, r, p, t, answer) },
	})
	if err != nil {
		h.writeError(ctx, w, err)
	}
}

// startAnswer makes the answer for the stored job.
type startAnswer func(stored *job.Job) (idempotency.Answer, error)

// applyStartAnswer returns the function that makes the answer to a start of the
// job of t. It reads the setting, the pool and the runners now, because the start
// changes none of them, and the function itself reads no store.
func (h *Handler) applyStartAnswer(ctx context.Context, t *target) startAnswer {
	freshRequired := h.freshGuard.Required(ctx)
	before := h.startedJob(ctx, &t.job, freshRequired)

	return func(stored *job.Job) (idempotency.Answer, error) {
		// Defense in depth: the service starts the job of the path. This check stays
		// so that a job of another namespace never answers under this one, whatever a
		// port of the service gives back.
		if stored.ID != t.job.ID || stored.Spec.Unit.Namespace() != t.ns.Name {
			return idempotency.Answer{}, errOtherNamespace
		}

		out := h.jobResponse(stored, freshRequired)
		out.Pool, out.MissingLabels, out.LabelWait = before.Pool, before.MissingLabels, before.LabelWait

		var buf bytes.Buffer
		if err := json.NewEncoder(&buf).Encode(out); err != nil {
			return idempotency.Answer{}, fmt.Errorf("encode the answer to a start: %w", err)
		}

		return idempotency.Answer{
			Status:  http.StatusCreated,
			Headers: map[string]string{"Content-Type": "application/json", "Etag": etagOf(stored)},
			Body:    buf.Bytes(),
		}, nil
	}
}

// serveApplyStart runs the start and writes what answer makes of the stored job.
func (h *Handler) serveApplyStart(
	w http.ResponseWriter, r *http.Request, p identity.Principal, t *target, answer startAnswer,
) {
	ctx := r.Context()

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

	out, err := answer(&j)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	idempotent.Write(w, out)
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
