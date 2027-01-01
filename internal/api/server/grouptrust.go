package server

import (
	"context"
	"errors"
	"io"
	"net/http"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/principal"
)

// groupTrustPath is the path of the trust of one group.
const groupTrustPath = groupPath + "/trust"

// errGroupTrustBody reports a trust change with a body. The method and the
// path say all of the change, so any byte of a body is not valid.
var errGroupTrustBody = errors.New("invalid group trust request: send no body")

// groupTrustResponse is the trust of one group on the wire.
type groupTrustResponse struct {
	// SetBy is the subject of the caller that marked the group as trusted.
	SetBy string `json:"setBy"`
	// SetAt is the time of the change.
	SetAt string `json:"setAt"`
}

// groupTrustOf returns t on the wire, or nil for a group that is not trusted.
func groupTrustOf(t principal.GroupTrust) *groupTrustResponse {
	if !t.Trusted() {
		return nil
	}

	return &groupTrustResponse{SetBy: t.SetBy(), SetAt: wireTime(t.SetAt())}
}

// groupTrustRoutes returns the rows of the trust of a group.
func (h *Handler) groupTrustRoutes() []Route {
	action := identity.ActionServerManageSignIn
	manage := []identity.Action{action}

	return []Route{
		authorizedRoute(http.MethodPut, groupTrustPath, manage, resolveServer,
			h.fresh(action, h.servePrincipalChange(action, changeGroupTrust((*principal.Service).TrustGroup)))),
		authorizedRoute(http.MethodDelete, groupTrustPath, manage, resolveServer,
			h.fresh(action, h.servePrincipalChange(action, changeGroupTrust((*principal.Service).ClearGroupTrust)))),
	}
}

// groupTrustWrite is one of the two writes of the trust of a group.
type groupTrustWrite func(
	svc *principal.Service, ctx context.Context, e audit.Entry, caller identity.Principal, id string,
) error

// changeGroupTrust serves PUT and DELETE /api/server/groups/{id}/trust. PUT
// marks the group as trusted from the identity provider, and DELETE ends that
// trust. Each answers 204, also when the group has that state already. An
// unknown group answers 404. A caller whose reach does not cover the reach of
// the group answers 403.
func changeGroupTrust(write groupTrustWrite) principalOp {
	return func(
		_ http.ResponseWriter, r *http.Request, svc *principal.Service, e audit.Entry, caller identity.Principal,
	) (principalResult, error) {
		id := r.PathValue("id")
		object := principal.GroupRef(id)

		// The read stops at the first byte, so it needs no size limit.
		//
		// Defense in depth: a refusal of the caller after the body never matches
		// io.EOF. The exact comparison stays so that no error that wraps io.EOF
		// ends the body.
		if n, err := io.ReadFull(r.Body, make([]byte, 1)); n != 0 || err != io.EOF {
			return failed(object), errGroupTrustBody
		}

		if err := write(svc, r.Context(), e, caller, id); err != nil {
			return failed(object), err
		}

		return ok(http.StatusNoContent, nil, object), nil
	}
}
