package server

import (
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/session"
)

// signInProviderRebindPath is the path of the rebind of one provider.
const signInProviderRebindPath = signInProviderPath + "/rebind"

var (
	errProviderRebindBody = errors.New(`invalid rebind body: provide {"url":"ldaps://...","reason":"..."} ` +
		`and, only for a lost record, "subject":"entryUUID" or "objectGUID"`)
	errNoRebind = errors.New("the server has no rebind service or no access service, so it refuses a rebind")
)

// providerRebindRequest is the body of a rebind.
type providerRebindRequest struct {
	URL    *string `json:"url"`
	Reason *string `json:"reason"`
	// Subject is the subject attribute of a provider whose record was lost.
	Subject *string `json:"subject"`
}

// providerRebindResponse is the effect of a rebind. PreviousURL is empty when
// the record of the provider was lost.
//
// Contract: never remove or rename these fields.
type providerRebindResponse struct {
	ID            string `json:"id"`
	URL           string `json:"url"`
	PreviousURL   string `json:"previousURL"`
	Subject       string `json:"subject"`
	EndedSessions int64  `json:"endedSessions"`
	Principals    int64  `json:"principals"`
	// KeptMemberships is the number of the group memberships from sign-ins through
	// the provider that stay.
	KeptMemberships int64 `json:"keptMemberships"`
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
		ID:            id,
		URL:           res.NewURL,
		PreviousURL:   res.OldURL,
		Subject:       res.Subject,
		EndedSessions: res.SessionsEnded,
		Principals:    res.Principals,

		KeptMemberships: res.KeptMemberships,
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

	res, err := h.rebindRequested(r, caller, id, &req)
	if err != nil {
		return none, withRefusedURL(req.URL, err)
	}

	return res, nil
}

// rebindRequested checks req and rebinds the provider id.
func (h *Handler) rebindRequested(
	r *http.Request, caller identity.Principal, id string, req *providerRebindRequest,
) (dirrebind.Result, error) {
	var none dirrebind.Result

	if req.URL == nil || req.Reason == nil {
		return none, errProviderRebindBody
	}

	// A present and empty attribute is not a missing one.
	if req.Subject != nil && *req.Subject == "" {
		return none, session.ErrDirectorySubject
	}

	if h.access == nil || h.signIn.rebind == nil {
		return none, errNoRebind
	}

	// Defense in depth: the connection of each sign-in refuses an address outside
	// the ranges of the operator too. This check stays so that a stored provider
	// never names one. It does not rely on that refusal.
	if err := h.signIn.admin.CheckDirectoryURL(r.Context(), id, *req.URL); err != nil {
		return none, err
	}

	return h.signIn.rebind.Rebind(
		r.Context(), callerEntry(r, caller, identity.ActionServerManageSignIn),
		dirrebind.Input{ProviderID: id, URL: *req.URL, Subject: valueOr(req.Subject, ""), Reason: *req.Reason},
		h.access.ProviderRebindCheck(r.Context(), caller),
	)
}
