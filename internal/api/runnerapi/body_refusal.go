package runnerapi

import (
	"net/http"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/pkg/identity"
)

// refuseBody records only the route and the verified runner identity.
// Join has no verified identity yet. Limit it by client address so a noisy
// caller cannot suppress entries for other clients.
func (h *Handler) refuseBody(r *http.Request, action identity.Action, runnerID string) {
	var p identity.Principal
	p.Subject = runnerID
	if runnerID == "" {
		p.Subject = "unverified-runner"
	}
	h.refusals.RecordKeyed(r.Context(), r, p, refusal.Denial{
		Action: action, Object: identity.ServerObject(), Reason: reasonInvalidBody, ReasonWithin: nil, Window: 0,
	}, refusal.KeyHint{Code: reasonInvalidBody, ByClient: runnerID == ""})
}
