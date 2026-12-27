package jobs

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/pkg/history"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/secret"
)

// maxVersionID bounds the ID of a log version of a request. A longer value is
// no ID.
const maxVersionID = 64

// The parts of the bound of the body of a redaction.
const (
	// escapedByteLen is the longest JSON form of one byte of a match: a
	// control byte is \u00XX, 6 bytes. A rune of 2 or 3 bytes is at most one
	// \uXXXX escape, 6 bytes too, so 6 bytes for each byte is the worst case.
	escapedByteLen = 6
	// escapedRuneLen is the longest JSON form of one rune of the reason: a rune
	// outside the Basic Multilingual Plane is a surrogate pair of two escapes.
	escapedRuneLen = 2 * escapedByteLen
	// substitutionFrame is the JSON around one match in the array.
	substitutionFrame = len(`{"match":""},`)
	// redactFrame is the room of the field names, the brackets and the white
	// space between the tokens of the body.
	redactFrame = 4 << 10
)

// maxRedactBody bounds the body of a redaction. It is derived from the bounds
// of the request, so that each request that the bounds allow fits, also when
// each byte is in its longest JSON form: job.MaxSubstitutions matches of
// job.MaxSubstitutionBytes escaped bytes, a version of maxVersionID escaped
// bytes, and a reason of history.MaxReasonLength escaped runes.
const maxRedactBody = int64(job.MaxSubstitutions*(substitutionFrame+escapedByteLen*job.MaxSubstitutionBytes) +
	escapedByteLen*maxVersionID + escapedRuneLen*history.MaxReasonLength + redactFrame)

// redactPath is the path of the redaction of the logs of a job.
const redactPath = jobPath + "/log-redactions"

// redactBody is the body of the request that redacts a log version. A field
// that is not in this type fails the request.
type redactBody struct {
	Version       string             `json:"version"`
	Substitutions []substitutionBody `json:"substitutions"`
	Reason        string             `json:"reason"`
}

// matchDescription is the description of the match of a substitution in the
// API description.
const matchDescription = "The text to replace: 1 to 4096 bytes of UTF-8 text after the JSON decode. " +
	"A JSON string holds only UTF-8 text, so a match cannot hold a byte that is not valid UTF-8. " +
	"The server refuses a body with such a byte or with a lone surrogate escape (400, request.body-invalid). " +
	"The server derives the limit of the body from the limits of the fields, so each request in those " +
	"limits fits, also with each byte in a \\u escape."

// substitutionBody is one text that the server replaces with the marker. The
// server never keeps it.
type substitutionBody struct {
	Match string `json:"match"`
}

// redactResponse is the answer to a redaction: the new log version and the
// number of places that the server replaced.
type redactResponse struct {
	Log             logRef `json:"log"`
	RedactedVersion string `json:"redactedVersion"`
	Matches         int    `json:"matches"`
}

// redactLog answers POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/log-redactions
// with the new log version. The route wrapper allowed job:read and unit:redact
// on the unit of the job. The job service checks both again, and the log
// version.
func (h *Handler) redactLog(w http.ResponseWriter, r *http.Request, p identity.Principal, t *target) {
	ctx := r.Context()

	if h.refuseDamaged(ctx, w, t) {
		return
	}

	if len(apidesc.HeaderValues(r, idempotencyHeader)) > 0 {
		h.recordRedactBoundaryRefusal(r, p, t)
		h.writeError(ctx, w, fmt.Errorf("%w: this route takes no Idempotency-Key", idempotency.ErrInvalidKey))

		return
	}

	var body redactBody

	err := textbody.Decode(w, r, maxRedactBody, &body)
	if err != nil {
		h.recordRedactBoundaryRefusal(r, p, t)
		h.writeError(ctx, w, err)

		return
	}

	subs, err := checkRedactBody(&body)
	if err != nil {
		h.recordRedactBoundaryRefusal(r, p, t)
		h.writeError(ctx, w, err)

		return
	}

	actor := job.Actor{Principal: p, Agent: "", Mode: "", ConfirmAuth: "", AuthAt: time.Time{}}

	req := job.RedactRequest{Version: body.Version, Substitutions: subs, Reason: body.Reason}

	next, err := h.starter.RedactLog(ctx, actor, t.job.ID, req)
	if err != nil {
		h.recordRedactRefusal(r, p, t, err)
		h.writeError(ctx, w, wrongState(err))

		return
	}

	h.writeJSON(ctx, w, http.StatusOK, redactResponse{
		Log: logRef{
			ID: next.ID, Version: next.Version, Size: next.Size, Closed: !next.ClosedAt.IsZero(),
			Redacted: !next.RedactedAt.IsZero(),
		},
		RedactedVersion: body.Version,
		Matches:         next.Matches,
	})
}

// Reasons of the audit entry of a refused redaction. Each is a fixed text: the
// entry never holds the text of an error, a match or a log line.
const (
	reasonRedactInvalid     = "redaction refused: the request is not valid"
	reasonRedactNotFound    = "redaction refused: no such log version"
	reasonRedactState       = "redaction refused: the log version is in a state that cannot be redacted"
	reasonRedactFence       = "redaction refused: the fence of the namespace does not match"
	reasonRedactUnsupported = "redaction refused: this server keeps no store for job logs"
)

// redactRefusalReason returns the reason of the audit entry for an error that
// RedactLog returned, and false for an error that is no refusal (a fault of the
// server writes no denial entry).
func redactRefusalReason(err error) (string, bool) {
	switch {
	case errors.Is(err, identity.ErrDenied):
		return refusal.ReasonFor(err), true
	case errors.Is(err, job.ErrNotFound), errors.Is(err, history.ErrItemNotFound):
		return reasonRedactNotFound, true
	case errors.Is(err, job.ErrInvalid), errors.Is(err, history.ErrInvalidRedaction):
		return reasonRedactInvalid, true
	case errors.Is(err, namespace.ErrFenced):
		return reasonRedactFence, true
	case errors.Is(err, job.ErrUnsupported):
		return reasonRedactUnsupported, true
	case errors.Is(err, history.ErrInProgress), errors.Is(err, history.ErrRedacted), errors.Is(err, history.ErrLatest),
		errors.Is(err, secret.ErrShredded), errors.Is(err, job.ErrConflict), errors.Is(err, job.ErrTransition),
		errors.Is(err, job.ErrOtherRedaction):
		return reasonRedactState, true
	default:
		return "", false
	}
}

// classifyRedaction maps the refusals that only a redaction gives. The answer to
// a match that is not in the log names the positions of the substitutions, never
// their text.
func classifyRedaction(err error) (problem.Problem, bool) {
	if errors.Is(err, job.ErrOtherRedaction) {
		return problem.Refused(err, http.StatusConflict, errcode.JobLogOtherRedaction), true
	}

	if u, ok := errors.AsType[*job.UnmatchedError](err); ok && u != nil {
		p := problem.New(http.StatusBadRequest, errcode.JobLogMatchNotFound, u.Error(),
			errcode.Quantity("unmatchedCount", int64(u.Unmatched)), errcode.Quantity("sentCount", int64(u.Sent)))
		p.Positions = u.Positions

		return p, true
	}

	return problem.Pass()
}

// recordRedactRefusal writes one audit entry for a redaction that the service
// refused: a denial of unit:redact, an unknown or foreign log version, a log
// version in a state that refuses it, and a refusal of the store. The entry
// names unit:redact on the unit that the route found and a fixed reason. An
// error that is no refusal writes none.
func (h *Handler) recordRedactRefusal(r *http.Request, p identity.Principal, t *target, err error) {
	reason, ok := redactRefusalReason(err)
	if !ok {
		return
	}

	h.recordRedactDenial(r, p, t, reason)
}

// recordRedactBoundaryRefusal writes the audit entry of a request that the
// handler refused before the service saw it. The reason is fixed: the entry
// never holds the body, a match or the text of the error.
func (h *Handler) recordRedactBoundaryRefusal(r *http.Request, p identity.Principal, t *target) {
	h.recordRedactDenial(r, p, t, reasonRedactInvalid)
}

// recordRedactDenial writes the entry of a refused redaction with a fixed reason.
func (h *Handler) recordRedactDenial(r *http.Request, p identity.Principal, t *target, reason string) {
	h.guard.Record(r.Context(), r, p, refusal.Denial{
		Action: identity.ActionUnitRedact, Object: t.obj, Reason: reason, ReasonWithin: nil, Window: 0,
	})
}

// validLogVersionID reports whether v is the prefix of a log version ID followed
// by lowercase letters and digits. The ID becomes part of a blob key, so the
// check is an allowlist.
//
// Defense in depth: the job service and the blob key check refuse a bad ID too;
// this check stays so that the handler does not rely on them.
func validLogVersionID(v string) bool {
	rest, ok := strings.CutPrefix(v, job.LogVersionIDPrefix)
	if !ok || rest == "" || len(v) > maxVersionID {
		return false
	}

	for i := range len(rest) {
		c := rest[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}

	return true
}

// checkRedactBody is the check of the body at the boundary: an allowlist for
// the sizes, and the rules of history.ValidateReason for the reason. It refuses
// a value and never changes it. An empty match is a refusal.
//
// Defense in depth: the job service checks the same values again.
func checkRedactBody(b *redactBody) ([]job.Substitution, error) {
	err := history.ValidateReason(b.Reason)
	if err != nil {
		return nil, fmt.Errorf("%w: reason: %w", job.ErrInvalid, err)
	}

	if !validLogVersionID(b.Version) {
		return nil, fmt.Errorf("%w: version must be a log version ID of at most %d bytes", job.ErrInvalid, maxVersionID)
	}

	if len(b.Substitutions) == 0 || len(b.Substitutions) > job.MaxSubstitutions {
		return nil, fmt.Errorf("%w: send 1 to %d substitutions", job.ErrInvalid, job.MaxSubstitutions)
	}

	subs := make([]job.Substitution, 0, len(b.Substitutions))

	for i := range b.Substitutions {
		m := b.Substitutions[i].Match
		if m == "" || len(m) > job.MaxSubstitutionBytes {
			return nil, fmt.Errorf("%w: the match of substitution %d must hold 1 to %d bytes", job.ErrInvalid, i+1,
				job.MaxSubstitutionBytes)
		}

		subs = append(subs, job.Substitution{Match: []byte(m)})
	}

	return subs, nil
}
