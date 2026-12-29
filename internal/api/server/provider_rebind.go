package server

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/pkg/identity"
)

// signInProviderRebindPath is the path of the rebind of one provider.
const signInProviderRebindPath = signInProviderPath + "/rebind"

var (
	errProviderRebindBody = errors.New(`invalid rebind body: provide {"url":"ldaps://...","reason":"..."}`)
	errNoRebind           = errors.New("the server has no rebind service or no access service, so it refuses a rebind")
)

// providerRebindRequest is the body of a rebind.
type providerRebindRequest struct {
	URL    *string `json:"url"`
	Reason *string `json:"reason"`
}

// providerRebindResponse is the effect of a rebind. PreviousURL is empty when
// the record of the provider was lost.
//
// Contract: never remove or rename these fields.
type providerRebindResponse struct {
	ID            string `json:"id"`
	URL           string `json:"url"`
	PreviousURL   string `json:"previousURL"`
	EndedSessions int64  `json:"endedSessions"`
	Principals    int64  `json:"principals"`
}

// rebindSignInProvider serves POST /api/server/sign-in-providers/{id}/rebind:
// it binds an LDAP provider to another directory and answers 200.
func (h *Handler) rebindSignInProvider(
	w http.ResponseWriter, r *http.Request, caller identity.Principal, _ identity.Object,
) {
	id := r.PathValue("id")

	res, err := h.rebindProvider(w, r, caller, id)
	if err != nil {
		h.failProviderChange(w, r, caller, id, err)

		return
	}

	w.Header().Set("Cache-Control", "no-store")
	h.writeJSON(r.Context(), w, http.StatusOK, providerRebindResponse{
		ID: id, URL: res.NewURL, PreviousURL: res.OldURL, EndedSessions: res.SessionsEnded, Principals: res.Principals,
	})
}

// rebindProvider checks the freshness of a console session, decodes the body
// of r and rebinds the provider id.
func (h *Handler) rebindProvider(
	w http.ResponseWriter, r *http.Request, caller identity.Principal, id string,
) (dirrebind.Result, error) {
	var none dirrebind.Result

	if err := h.checkFreshAuth(r); err != nil {
		return none, err
	}

	var req providerRebindRequest
	if err := decodeStrict(w, r, &req, errProviderRebindBody); err != nil {
		return none, err
	}

	if req.URL == nil || req.Reason == nil {
		return none, errProviderRebindBody
	}

	if h.access == nil || h.signIn.rebind == nil {
		return none, errNoRebind
	}

	return h.signIn.rebind.Rebind(
		r.Context(), callerEntry(r, caller, identity.ActionServerManageSignIn),
		dirrebind.Input{ProviderID: id, URL: *req.URL, Reason: *req.Reason},
		h.access.ProviderRebindCheck(r.Context(), caller),
	)
}
