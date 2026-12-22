package profile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/profile"
)

// rollbackBody is the body of a rollback: the revision whose document the
// rollback saves again.
type rollbackBody struct {
	Revision int    `json:"revision"`
	Reason   string `json:"reason,omitempty"`
}

// retractBody is the body of a retract. A replacement of 0 or none names the
// newest earlier revision that is not retracted.
type retractBody struct {
	Replacement int    `json:"replacement,omitempty"`
	Reason      string `json:"reason"`
}

// maxSmallBodyBytes bounds the body of a rollback and of a retract.
const maxSmallBodyBytes = 4 << 10

// rollback serves POST /profiles/{profile}/rollback.
func (h *Handler) rollback(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	var body rollbackBody
	if err := route.DecodeBody(w, r, maxSmallBodyBytes, &body); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if body.Revision < 1 {
		h.writeError(ctx, w, fmt.Errorf("%w: revision must be 1 or more", profile.ErrInvalid))

		return
	}

	h.write(w, r, p, obj, writeOp{
		do: func(a *profile.Actor, t profile.Target, base int) (profile.Profile, profile.Revision, error) {
			a.By.Reason = body.Reason

			return h.profiles.Rollback(ctx, a, t, base, body.Revision)
		},
		status: http.StatusCreated,
	})
}

// retract serves POST /profiles/{profile}/revisions/{revision}/retract. An
// If-Match header is optional: with it, a retract on a stale read answers
// 412.
func (h *Handler) retract(w http.ResponseWriter, r *http.Request, p identity.Principal, obj identity.Object) {
	ctx := r.Context()

	// Defense in depth: the service refuses a number that is not below the
	// newest revision. The upper bound stays so that a number above the
	// 32-bit page limit of the stores never reaches them, and does not rely on
	// the service.
	number, err := strconv.Atoi(r.PathValue("revision"))
	if err != nil || number < 1 || number > math.MaxInt32 {
		h.writeError(ctx, w, problem.BadRequest(errcode.RequestInvalidPath, "revision must be a number of 1 or more"))

		return
	}

	var body retractBody
	if err = route.DecodeBody(w, r, maxSmallBodyBytes, &body); err != nil {
		h.writeError(ctx, w, err)

		return
	}

	target, err := targetOf(r, obj)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	a := actorOf(r, p)

	got, err := h.profiles.Locate(ctx, a, target, identity.ActionProfileManage)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if base, ok, matchErr := ifMatch(r, got); matchErr != nil || (ok && base != got.Latest) {
		h.writeError(ctx, w, errPrecondition)

		return
	}

	target.Ref = profile.RefByID(got.ID)
	a.By.Reason = body.Reason

	updated, rev, err := h.profiles.Retract(ctx, a, target, number, body.Replacement)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	h.send(ctx, w, retractedAnswer(), profile.Written{Profile: updated, Revision: &rev, Tag: nil, Labels: nil})
}

// retractedAnswer answers a retract: 200 with the retracted revision.
func retractedAnswer() answerFunc {
	return func(result any) (idempotency.Answer, error) {
		w, ok := result.(profile.Written)
		if !ok || w.Revision == nil {
			return idempotency.Answer{}, errWrittenResult
		}

		var buf bytes.Buffer
		if err := json.NewEncoder(&buf).Encode(toRevision(*w.Revision)); err != nil {
			return idempotency.Answer{}, fmt.Errorf("encode revision: %w", err)
		}

		return idempotency.Answer{
			Headers: map[string]string{headerContentType: contentTypeJSON, "ETag": w.Profile.ETag()},
			Body:    buf.Bytes(), Status: http.StatusOK,
		}, nil
	}
}
