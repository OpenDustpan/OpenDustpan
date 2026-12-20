package server

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/accesstoken"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/ipallow"
)

// Audit actions of a change of the IP allowlist of an access token. They are
// audit values only, never authorization actions: the route checks the
// action of a revoke.
const (
	tokenListSetAction    identity.Action = "token:set-ip-allowlist"
	tokenListRemoveAction identity.Action = "token:remove-ip-allowlist"
)

// errTokenListWiden refuses a request made with an access token that would
// widen or remove the IP allowlist of that same token. The list stays.
var errTokenListWiden = &codedError{
	status: http.StatusForbidden, code: errcode.IPAllowlistWidenRefused, args: nil,
	message: "a request made with this access token cannot widen or remove its own IP allowlist: " +
		"send a narrower list, or change the list from a console session",
}

// tokenListError returns the coded answer of a refused change of a token
// list: 403 ip-allowlist.widen-refused for a widening of the own list, 400
// ip-allowlist.invalid-cidr for a bad list, and err for any other error.
func tokenListError(err error) error {
	switch {
	case errors.Is(err, accesstoken.ErrListWidening):
		return errTokenListWiden
	case errors.Is(err, ipallow.ErrInvalidList):
		return &codedError{
			status: http.StatusBadRequest, code: errcode.IPAllowlistInvalidCIDR, args: nil,
			message: "the IP allowlist is not valid: " + err.Error(),
		}
	default:
		return err
	}
}

// errTokenListBody names the body that a change of a token list needs.
var errTokenListBody = errors.New(`invalid token IP allowlist body: provide {"cidrs":["203.0.113.0/24", ...]}`)

// tokenListRequest is the body of a change of a token list. The pointer tells
// a missing or null field from an empty list, so a change must name "cidrs".
type tokenListRequest struct {
	CIDRs *[]string `json:"cidrs"`
}

// setTokenList returns the op of PUT .../ip-allowlist in scope: it replaces
// the IP allowlist of the token in the path and answers 200 with the token.
// A request made with that token itself may only narrow the list.
func setTokenList(scope accesstoken.Scope) tokenOp {
	return func(
		w http.ResponseWriter, r *http.Request, svc *accesstoken.Service, p identity.Principal, e audit.Entry,
	) (principalResult, error) {
		object := tokenObject(r, svc)

		var req tokenListRequest
		if err := decodeStrict(w, r, &req, errTokenListBody); err != nil {
			return failed(object), err
		}

		if req.CIDRs == nil {
			return failed(object), errTokenListBody
		}

		set := svc.SetOwnIPAllowlist
		if scope == accesstoken.ScopeService {
			set = svc.SetServiceIPAllowlist
		}

		t, err := set(r.Context(), p, e, r.PathValue("id"), *req.CIDRs)
		if err != nil {
			return failed(object), tokenListError(err)
		}

		return ok(http.StatusOK, tokenOf(t, svc.Now()), object), nil
	}
}

// clearTokenList returns the op of DELETE .../ip-allowlist in scope: it
// removes the IP allowlist of the token in the path and answers 204. A
// request made with that token itself cannot remove its list.
func clearTokenList(scope accesstoken.Scope) tokenOp {
	return func(
		_ http.ResponseWriter, r *http.Request, svc *accesstoken.Service, p identity.Principal, e audit.Entry,
	) (principalResult, error) {
		object := tokenObject(r, svc)

		remove := svc.ClearOwnIPAllowlist
		if scope == accesstoken.ScopeService {
			remove = svc.ClearServiceIPAllowlist
		}

		if _, err := remove(r.Context(), p, e, r.PathValue("id")); err != nil {
			return failed(object), tokenListError(err)
		}

		return ok(http.StatusNoContent, nil, object), nil
	}
}

// tokenListRoutes returns the rows of the IP allowlist of an access token. The
// own rows need token:manage-own on the caller, and the service only lets
// the maker change the list. The service rows need principal:manage-tokens on
// the service principal of the token, and answer the same 403 for a token
// that does not exist, a personal token and a refused caller.
func (h *Handler) tokenListRoutes() []Route {
	own := []identity.Action{identity.ActionTokenManageOwn}
	service := []identity.Action{identity.ActionPrincipalManageTokens}

	return []Route{
		{
			Method: http.MethodPut, Path: ownTokenPath + "/ip-allowlist", Scope: ScopeAuthorized, Actions: own,
			Resolve: resolveCaller, ActionsFor: nil, OpaqueDenial: false,
			Serve: h.serveTokenChange(tokenListSetAction, setTokenList(accesstoken.ScopeOwn)),
		},
		{
			Method: http.MethodDelete, Path: ownTokenPath + "/ip-allowlist", Scope: ScopeAuthorized, Actions: own,
			Resolve: resolveCaller, ActionsFor: nil, OpaqueDenial: false,
			Serve: h.serveTokenChange(tokenListRemoveAction, clearTokenList(accesstoken.ScopeOwn)),
		},
		{
			Method: http.MethodPut, Path: serviceTokenPath + "/ip-allowlist", Scope: ScopeAuthorized,
			Actions: service, Resolve: h.resolveTokenOwner, ActionsFor: nil, OpaqueDenial: true,
			Serve: h.serveTokenChange(tokenListSetAction, opaqueTokenState(setTokenList(accesstoken.ScopeService))),
		},
		{
			Method:       http.MethodDelete,
			Path:         serviceTokenPath + "/ip-allowlist",
			Scope:        ScopeAuthorized,
			Actions:      service,
			Resolve:      h.resolveTokenOwner,
			ActionsFor:   nil,
			OpaqueDenial: true,
			Serve: h.serveTokenChange(
				tokenListRemoveAction,
				opaqueTokenState(clearTokenList(accesstoken.ScopeService)),
			),
		},
	}
}
