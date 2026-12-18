package refusal

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/dependency"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/identity"
)

// RecordFollowerRefusal records only a refusal from the follower check.
// The delete transaction rolled back. Never include a follower name or
// the error of the database in the reason.
func (r *Recorder) RecordFollowerRefusal(req *http.Request, p identity.Principal, obj identity.Object, err error) {
	var reason string
	switch {
	case errors.Is(err, dependency.ErrReadFollowers):
		reason = dependency.ErrReadFollowers.Error()
	case errors.Is(err, dependency.ErrHasDependents):
		reason = errcode.TriggerDependents
	default:
		return
	}

	r.RecordKeyed(
		req.Context(),
		req,
		p,
		Denial{Action: identity.ActionUnitManage, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0},
		KeyHint{Code: reason, ByClient: false},
	)
}
