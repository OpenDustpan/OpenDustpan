package drift

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"opendustpan.org/opendustpan/internal/api/admit"
	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/drift"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
)

const (
	// maxStartBody bounds the body of a request to start a drift check. A
	// request has a pool, a location and a reason: far less.
	maxStartBody = 64 << 10
	// channelHeader declares where a request comes from.
	channelHeader = "Dustpan-Channel"
	// idempotencyHeader is the header of the key that this route refuses.
	idempotencyHeader = "Idempotency-Key"
)

// startBody is the body of the request that starts a drift check. The body is
// optional: with none, the server takes the only job pool of the namespace and
// the code location that it knows. The server fixes the operation, the purpose,
// the source kind, the executor and the steps. A client never sends them, and
// a field that is not in this type fails the request.
type startBody struct {
	Pool     *string          `dustpan:"optional" json:"pool"`
	Location *locationRequest `dustpan:"optional" json:"location"`
	Reason   *string          `dustpan:"optional" json:"reason"`
}

type locationRequest struct {
	Connection string `dustpan:"optional" json:"connection"`
	Repository string `dustpan:"optional" json:"repository"`
	Ref        string `dustpan:"optional" json:"ref"`
	Directory  string `dustpan:"optional" json:"directory"`
	Revision   string `dustpan:"optional" json:"revision"`
}

// checkResponse is the answer to a request that starts a drift check: the job
// that runs it. The result of the check is not in the answer. It appears in the
// drift read when the job ends.
//
// Contract: never remove or rename these fields.
type checkResponse struct {
	JobID string       `json:"jobId"` //nolint:tagliatelle // The description of the API demands camelCase: jobId.
	Unit  unitResponse `json:"unit"`
}

// startCheck answers POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/drift-checks
// with 202 and the job that runs the check. The route wrapper already allowed
// namespace:read, unit:read and unit:run-plan. The job service checks the start
// action again and applies the gates, the manual locks, the freezes and the
// limits of open jobs of the namespace. The source kind of the job is always
// api: no field of the body changes it.
func (h *Handler) startCheck(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	// The service gives two starts of one unit in one minute one job, so this
	// route takes no key. The server never ignores a key without an error.
	if len(apidesc.HeaderValues(r, idempotencyHeader)) > 0 {
		h.writeError(ctx, w, fmt.Errorf("%w: this route takes no %s header: two starts of one unit in one minute "+
			"give one job", errBody, idempotencyHeader))

		return
	}

	body, err := readStartBody(w, r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if err = h.checkLocation(r, p, t, body); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	req := checkRequest(r, t, body)

	// Defense in depth: the drift service validates the request too. This
	// check stays so that a text that the server cannot keep is refused at the
	// boundary, before another layer holds it.
	if err = req.Validate(); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	// A check starts a job, which inserts a durable operation that only a
	// worker runs.
	if err = admit.Start(ctx, h.workers); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	actor := job.Actor{Principal: p, Agent: "", Mode: "", ConfirmAuth: "", AuthAt: time.Time{}}

	id, err := h.checker.Check(ctx, actor, req)
	if err != nil {
		// Every refusal of the start writes an audit entry, not only the
		// refusal of the Authorizer: a policy, an agent mode, a freeze, a
		// limit and a gate refuse the person too.
		if denial, ok := refusal.Start(err, t.obj); ok {
			h.guard.Record(ctx, r, p, denial)
		}

		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("Location", "/api/dustpan/v1/namespaces/"+url.PathEscape(t.ns.Name.String())+"/jobs/"+
		url.PathEscape(string(id)))

	h.writeJSON(ctx, w, http.StatusAccepted, checkResponse{JobID: string(id), Unit: toUnitResponse(t)})
}

// checkLocation refuses a code location whose repository job.CheckRepository
// refuses, for example a URL with credentials or with an address as its host.
// The refusal writes an audit entry, like each other refusal of the start. The
// entry holds a fixed reason and never the repository.
//
// Defense in depth: the planner of the job service checks the whole code
// location. This check stays so that a repository with credentials is refused
// at the boundary, before any other layer holds it.
func (h *Handler) checkLocation(r *http.Request, p identity.Principal, t *target, b *startBody) error {
	if b.Location == nil {
		return nil
	}

	if err := job.CheckRepository(b.Location.Repository); err != nil {
		h.guard.Record(r.Context(), r, p, refusal.Denial{
			Action: identity.ActionUnitRunPlan, Object: t.obj, Reason: reasonLocation, ReasonWithin: nil, Window: 0,
		})

		return fmt.Errorf("location: %w", err)
	}

	return nil
}

// checkRequest builds the request to the checker from the body and the request.
func checkRequest(r *http.Request, t *target, b *startBody) drift.CheckRequest {
	facts := requestfacts.Read(r, sessionauth.AuditChannel(r, channelHeader))

	req := drift.CheckRequest{
		Unit: t.obj, Location: job.Location{Connection: "", Repository: "", Ref: "", Directory: "", Revision: ""},
		Pool: "", Reason: "", Channel: facts.Channel(), SourceIP: facts.SourceIP(),
		UserAgent: facts.UserAgent(), RequestID: facts.RequestID(),
	}

	// The pool and the code location decide which hosts run which code. The
	// body may name them, and the job service then checks the extra actions:
	// namespace:manage-runners for a pool, unit:define-steps for a location and
	// namespace:use-git-host-connection for the connection of a location.
	if b.Pool != nil {
		req.Pool = *b.Pool
	}

	if b.Reason != nil {
		req.Reason = *b.Reason
	}

	if l := b.Location; l != nil {
		req.Location = job.Location{
			Connection: l.Connection, Repository: l.Repository, Ref: l.Ref, Directory: l.Directory,
			Revision: l.Revision,
		}
	}

	return req
}

// reasonLocation is the reason of the entry of a start whose code location
// names a repository that the server refuses. The entry never holds the text of
// the error.
const reasonLocation = "the repository of the code location is not valid"

// readStartBody reads and decodes the optional body. An empty body is no body.
// It refuses a body above maxStartBody bytes, an unknown field, a value that
// is null and data after the document. checkLocation checks the repository.
func readStartBody(w http.ResponseWriter, r *http.Request) (*startBody, error) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxStartBody))
	if err != nil {
		return nil, fmt.Errorf("%w: send at most %d bytes of JSON", errBody, maxStartBody)
	}

	if len(bytes.TrimSpace(raw)) == 0 {
		return &startBody{Pool: nil, Location: nil, Reason: nil}, nil
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	var body startBody
	if err := dec.Decode(&body); err != nil {
		return nil, fmt.Errorf("%w: send one JSON object with a known field set", errBody)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: send one JSON object only", errBody)
	}

	return &body, nil
}
