package refusal

import (
	"context"
	"net/http"

	"opendustpan.org/opendustpan/internal/outputsharesvc"
	"opendustpan.org/opendustpan/internal/requestfacts"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/identity"
)

// Keep sharing checks separate from the authorization of the route.
const sharingCheck = "output-sharing"

// WithOutputRead records personal denials through the same recorder as the
// route. A job uses the observed fields with its own denial budget.
func (r *Recorder) WithOutputRead(ctx context.Context, req *http.Request) context.Context {
	facts := requestfacts.Read(req, sessionauth.AuditChannel(req, channelHeader))
	return outputsharesvc.WithReadAudit(
		ctx,
		facts,
		func(ctx context.Context, p identity.Principal, u identity.Object, reason string) {
			r.RecordKeyed(
				ctx,
				req,
				p,
				Denial{Action: identity.ActionUnitReadOutputs, Object: u, Reason: reason, ReasonWithin: nil, Window: 0},
				KeyHint{Code: sharingCheck, ByClient: false},
			)
		},
	)
}
