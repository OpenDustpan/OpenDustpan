package runnerapi

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/identity"
)

const (
	// unverifiedRunner is the subject of the entry of a refused body when no
	// runner proved its key yet.
	unverifiedRunner = "unverified-runner"
	// actionBodyRefused is the action of the entry of a body that the route
	// wrapper refuses before any handler runs: a body that is too large or
	// that cannot be read.
	actionBodyRefused identity.Action = "runner.body.refused"
	// unverifiedCaller is the subject of the entry of a body that the route
	// wrapper refuses. The wrapper serves runner-key routes and job-token
	// claim routes, and it reads the body before any credential is checked,
	// so the entry cannot name a runner or a job.
	unverifiedCaller = "unverified-caller"
)

// refuseBody records only the route and the verified runner identity.
// Join has no verified identity yet. Limit it by client address so a noisy
// caller cannot suppress entries for other clients.
func (h *Handler) refuseBody(r *http.Request, action identity.Action, runnerID string) {
	var p identity.Principal
	p.Subject = runnerID
	if runnerID == "" {
		p.Subject = unverifiedRunner
	}
	h.refusals.RecordKeyed(r.Context(), r, p, refusal.Denial{
		Action: action, Object: identity.ServerObject(), Reason: reasonInvalidBody, ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: reasonInvalidBody, ByClient: runnerID == ""})
}

// refuseUnreadBody records a body that the route wrapper could not read or
// that is above the limit. The wrapper reads the body before it checks a
// proof or a token, so the entry names no caller, and the limiter keys it by
// client. The reason is fixed and the entry holds no byte of the body.
func (h *Handler) refuseUnreadBody(r *http.Request, err error) {
	reason := endRefusedBodyTooLarge
	if _, unreadable := errors.AsType[bodyUnreadableError](err); unreadable {
		reason = endRefusedBodyUnreadable
	}

	var p identity.Principal
	p.Subject = unverifiedCaller
	h.refusals.RecordKeyed(r.Context(), r, p, refusal.Denial{
		Action: actionBodyRefused, Object: identity.ServerObject(), Reason: reason, ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: reason, ByClient: true})
}
