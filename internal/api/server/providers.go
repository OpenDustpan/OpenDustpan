package server

// Sign-in provider routes of the installation API. The providers belong to
// the installation, so every route acts on the object @server:
//
//   - server:read-tokens lists and reads the providers, as it reads the
//     session policy,
//   - server:manage-sign-in creates, changes and deletes them.
//
// The list holds the providers of the configuration of the server too,
// with the source "static": the API never changes them. No answer holds a
// client secret, only clientSecretSet. A change from a console session
// needs a sign-in inside the fresh-authentication window.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"

	"opendustpan.org/opendustpan/internal/dirrebind"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/signinpath"
	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/localuser"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/session"
)

// Paths of the sign-in provider routes. They are not under
// /api/server/sign-in/, where a provider ID names the start of a sign-in.
const (
	signInProvidersPath = "/api/server/sign-in-providers"
	signInProviderPath  = "/api/server/sign-in-providers/{id}"
)

// Sources of a provider on the wire.
const (
	providerSourceAPI    = "api"
	providerSourceStatic = "static"
)

// Errors of the sign-in provider routes.
var (
	errProviderCreateBody = errors.New(`invalid sign-in provider body: provide {"id":"...","issuer":"https://...",` +
		`"clientID":"...","clientSecret":"..."}, or {"id":"...","mode":"cas","cas":{"serverURL":"https://...",` +
		`"subjectAttribute":"..."}}, or {"id":"...","mode":"header","header":{"issuer":"...","audience":"...",` +
		`"keyURL":"https://...","trustedProxies":["..."]}}, and optionally displayName, scopes, autoCreate and enabled`)
	errProviderChangeBody = errors.New(`invalid sign-in provider change: provide "version" and one or more of ` +
		`issuer, displayName, clientID, clientSecret, scopes, cas, header, ldap, autoCreate and enabled`)
	errProviderLDAPBody = errors.New(`invalid LDAP provider body: provide {"id":"...","mode":"ldap","ldap":{"url":` +
		`"ldaps://...","bindDn":"...","bindPasswordRef":"env:... or file:/...","baseDn":"...","userFilter":"..."}} ` +
		`and optionally displayName, autoCreate, enabled and the other ldap fields, and no field of another mode`)
)

// providerResponse is one sign-in provider on the wire. Source is "api"
// for a provider of the API and "static" for a provider of the
// configuration of the server, which has no version or times in the answer.
// Its issuer, client ID and scopes are the effective values of the settings. ClientSecretSet is true when the
// provider has a client secret; no answer holds the secret.
//
// Contract: never remove or rename these fields.
type providerResponse struct {
	CreatedAt       *string  `json:"createdAt"`
	UpdatedAt       *string  `json:"updatedAt"`
	ID              string   `json:"id"`
	Source          string   `json:"source"`
	Issuer          string   `json:"issuer"`
	DisplayName     string   `json:"displayName"`
	ClientID        string   `json:"clientID"`
	Scopes          []string `json:"scopes"`
	Version         int64    `json:"version"`
	AutoCreate      bool     `json:"autoCreate"`
	Enabled         bool     `json:"enabled"`
	ClientSecretSet bool     `json:"clientSecretSet"`
	// IssuerRefused is true for a stored provider whose issuer the server
	// now refuses, for example a row from an older version or a restored
	// backup. Such a provider cannot sign a person in. PATCH it with
	// {"enabled": false} to disable it.
	IssuerRefused bool `json:"issuerRefused"`
	// OffReason tells why a provider of the configuration of the server is
	// off: "issuer-not-recorded" or "issuer-changed". It is absent for a
	// provider that is on, and for a provider of the API.
	OffReason string `json:"offReason,omitempty"`
	// Unreadable names the settings of a stored provider whose stored value the
	// server cannot read: "scopes" or "header.trustedProxies". It is empty for a
	// provider with no such setting. A provider with one cannot sign a person in.
	// PATCH it with a new value of each named setting, or delete it.
	Unreadable []string `json:"unreadable"`
	// Damage says why the server cannot use the stored provider. It is empty for
	// a sound provider. A damaged provider signs nobody in and is no sign-in path,
	// also when enabled is true. PATCH the setting that it names, disable the
	// provider or delete it.
	Damage string `json:"damage"`
	// SettingsRefused is true for a stored LDAP provider whose settings the
	// server cannot read, for example a row from another version or a restored
	// backup. Such a provider has no ldap field and cannot sign a person in. PATCH
	// it with {"version": <current version>, "enabled": false} to disable it.
	SettingsRefused bool `json:"settingsRefused"`
	// Mode is "oidc", "oauth", "cas", "header" or "ldap". The four fields
	// below are set for "oauth" only, CAS for "cas" only, Header for "header"
	// only, and LDAP for "ldap" only.
	Mode             string          `json:"mode"`
	AuthorizationURL string          `json:"authorizationURL,omitempty"`
	TokenURL         string          `json:"tokenURL,omitempty"`
	UserinfoURL      string          `json:"userinfoURL,omitempty"`
	Claims           *providerClaims `json:"claims,omitempty"`
	CAS              *providerCAS    `json:"cas,omitempty"`
	Header           *providerHeader `json:"header,omitempty"`
	LDAP             *providerLDAP   `json:"ldap,omitempty"`
	// Warnings says what the caller must do after the change. Only the answer
	// of a change can have it.
	Warnings []string `json:"warnings,omitempty"`
}

// providerCAS holds the settings of a provider in the cas mode: the base URL
// of the CAS server and the attribute that identifies a person. The CAS user
// never identifies a person. AllowedRanges are the effective private-network
// ranges that a connection to a CAS server may reach. They come from the
// configuration of the server, so a request cannot set them.
type providerCAS struct {
	AllowedRanges    []string `json:"allowedRanges"`
	ServerURL        string   `json:"serverURL"`
	SubjectAttribute string   `json:"subjectAttribute"`
}

// providerCASChange holds the CAS settings in a request. A create needs both.
// A change keeps the value of a missing field.
type providerCASChange struct {
	ServerURL        *string `json:"serverURL"`
	SubjectAttribute *string `json:"subjectAttribute"`
}

// warningNoAdministratorLeft is the warning of a disable after which no site
// administrator whose role has no end can sign in.
const warningNoAdministratorLeft = "no site administrator whose role has no end can sign in now. " +
	"Make a new site administrator before the temporary access ends"

// providerClaims is the claim mapping of a provider in the oauth mode: the
// names of the claims of the user-info answer that give the display name. The
// sub claim always identifies the person, so it is not in the mapping.
type providerClaims struct {
	Name     string `json:"name"`
	Username string `json:"username"`
	Email    string `json:"email"`
}

// providerClaimsChange is the claim mapping in a request. A missing claim
// takes its default at a create, and keeps its value at a change. The strict
// decode refuses a subject claim: a claim that can change must not identify a
// person.
type providerClaimsChange struct {
	Name     *string `json:"name"`
	Username *string `json:"username"`
	Email    *string `json:"email"`
}

// providersResponse is the list of the sign-in providers, ordered by ID.
//
// Contract: never remove or rename the providers field.
type providersResponse struct {
	Providers []providerResponse `json:"providers"`
}

// providerCreateRequest is the body of a new provider. displayName is the
// ID when absent; scopes is empty when absent; enabled is true when
// absent; mode is "oidc" when absent. autoCreate is true when absent for
// the oidc, the cas and the header mode, and false for the oauth mode: any account at a
// plain OAuth 2.0 provider can sign in. A provider in the oidc mode
// needs issuer; a provider in the oauth mode needs authorizationURL,
// tokenURL and userinfoURL, and no issuer. A provider in the cas mode needs
// cas, and one in the header mode needs header. Neither of them has a clientID,
// a clientSecret or scopes.
type providerCreateRequest struct {
	ID               *string               `json:"id"`
	Mode             *string               `json:"mode"`
	AuthorizationURL *string               `json:"authorizationURL"`
	TokenURL         *string               `json:"tokenURL"`
	UserinfoURL      *string               `json:"userinfoURL"`
	Claims           *providerClaimsChange `json:"claims"`
	CAS              *providerCASChange    `json:"cas"`
	Header           *providerHeaderChange `json:"header"`
	Issuer           *string               `json:"issuer"`
	DisplayName      *string               `json:"displayName"`
	ClientID         *string               `json:"clientID"`
	ClientSecret     *string               `json:"clientSecret"`
	Scopes           *[]string             `json:"scopes"`
	LDAP             *providerLDAPRequest  `json:"ldap"`
	AutoCreate       *bool                 `json:"autoCreate"`
	Enabled          *bool                 `json:"enabled"`
}

// providerChangeRequest is the body of a provider change. version is the
// version that the change read. A missing field keeps its value.
type providerChangeRequest struct {
	Mode             *string               `json:"mode"`
	AuthorizationURL *string               `json:"authorizationURL"`
	TokenURL         *string               `json:"tokenURL"`
	UserinfoURL      *string               `json:"userinfoURL"`
	Claims           *providerClaimsChange `json:"claims"`
	CAS              *providerCASChange    `json:"cas"`
	Header           *providerHeaderChange `json:"header"`
	Issuer           *string               `json:"issuer"`
	DisplayName      *string               `json:"displayName"`
	ClientID         *string               `json:"clientID"`
	ClientSecret     *string               `json:"clientSecret"`
	Scopes           *[]string             `json:"scopes"`
	LDAP             *providerLDAPRequest  `json:"ldap"`
	AutoCreate       *bool                 `json:"autoCreate"`
	Enabled          *bool                 `json:"enabled"`
	Version          *int64                `json:"version"`
}

// onlyDisables reports whether the request sets the provider to disabled and
// holds no other field.
func (req *providerChangeRequest) onlyDisables() bool {
	if req.Enabled == nil || *req.Enabled {
		return false
	}

	rest := *req
	rest.Enabled, rest.Version = nil, nil

	var none providerChangeRequest

	return rest == none
}

// signInProviderRoutes returns the sign-in provider rows of the route
// table. A handler with no provider service mounts no route.
func (h *Handler) signInProviderRoutes() []Route {
	if h.signIn == nil || h.signIn.admin == nil {
		return nil
	}

	read := []identity.Action{identity.ActionServerReadTokens}
	manage := []identity.Action{identity.ActionServerManageSignIn}

	return []Route{
		{
			Method: http.MethodGet, Path: signInProvidersPath, Scope: ScopeAuthorized, Actions: read,
			Resolve: resolveServer, ActionsFor: nil, OpaqueDenial: false, Serve: h.listSignInProviders,
		},
		{
			Method: http.MethodPost, Path: signInProvidersPath, Scope: ScopeAuthorized, Actions: manage,
			Resolve: resolveServer, ActionsFor: nil, OpaqueDenial: false, Serve: h.createSignInProvider,
		},
		{
			Method: http.MethodGet, Path: signInProviderPath, Scope: ScopeAuthorized, Actions: read,
			Resolve: resolveServer, ActionsFor: nil, OpaqueDenial: false, Serve: h.readSignInProvider,
		},
		{
			Method: http.MethodPatch, Path: signInProviderPath, Scope: ScopeAuthorized, Actions: manage,
			Resolve: resolveServer, ActionsFor: nil, OpaqueDenial: false, Serve: h.changeSignInProvider,
		},
		{
			Method: http.MethodDelete, Path: signInProviderPath, Scope: ScopeAuthorized, Actions: manage,
			Resolve: resolveServer, ActionsFor: nil, OpaqueDenial: false, Serve: h.deleteSignInProvider,
		},
		{
			Method: http.MethodPost, Path: signInProviderRebindPath, Scope: ScopeAuthorized, Actions: manage,
			Resolve: resolveServer, ActionsFor: nil, OpaqueDenial: false, Serve: h.rebindSignInProvider,
		},
	}
}

// listSignInProviders serves GET /api/server/sign-in-providers.
func (h *Handler) listSignInProviders(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()

	stored, err := h.signIn.admin.List(ctx)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	out := providersResponse{Providers: make([]providerResponse, 0,
		len(h.signIn.providers)+len(h.signIn.passwordProviders)+len(stored))}

	static := make(map[string]providerResponse, len(h.signIn.providers)+len(h.signIn.passwordProviders))

	for id := range h.signIn.providers {
		static[id] = staticProviderOf(h.signIn.providers[id], h.signIn.offReason(id))
	}

	for id := range h.signIn.passwordProviders {
		p := h.signIn.passwordProviders[id]
		static[id] = passwordProviderOf(&p, h.signIn.offReason(id))
	}

	for _, id := range slices.Sorted(maps.Keys(static)) {
		out.Providers = append(out.Providers, static[id])
	}

	for i := range stored {
		if _, isStatic := static[stored[i].ID]; !isStatic {
			out.Providers = append(out.Providers, h.storedProvider(&stored[i]))
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	h.writeJSON(ctx, w, http.StatusOK, out)
}

// readSignInProvider serves GET /api/server/sign-in-providers/{id}.
func (h *Handler) readSignInProvider(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()
	id := r.PathValue("id")

	if p, ok := h.signIn.providers[id]; ok {
		h.writeJSON(ctx, w, http.StatusOK, staticProviderOf(p, h.signIn.offReason(id)))

		return
	}

	if p, ok := h.signIn.passwordProviders[id]; ok {
		w.Header().Set("Cache-Control", "no-store")
		h.writeJSON(ctx, w, http.StatusOK, passwordProviderOf(&p, h.signIn.offReason(id)))

		return
	}

	p, err := h.signIn.admin.Get(ctx, id)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	w.Header().Set("Cache-Control", "no-store")
	h.writeJSON(ctx, w, http.StatusOK, h.storedProvider(&p))
}

// createSignInProvider serves POST /api/server/sign-in-providers: it
// answers 201 with the new provider.
func (h *Handler) createSignInProvider(
	w http.ResponseWriter, r *http.Request, caller identity.Principal, _ identity.Object,
) {
	ctx := r.Context()

	p, err := h.createProvider(w, r, caller)
	if err != nil {
		h.failProviderChange(w, r, caller, p.ID, err)

		return
	}

	h.writeJSON(ctx, w, http.StatusCreated, h.storedProvider(&p))
}

const (
	// maxBundleBodyBytes is the space of a certificate bundle in a body: a bundle
	// has at most 64 KiB, and JSON writes a line break as two bytes.
	maxBundleBodyBytes = 128 << 10
	// maxProviderBodyBytes bounds the body of a create and of a change of a sign-in
	// provider. The fields next to the bundle have the space of a principal body.
	maxProviderBodyBytes = maxBundleBodyBytes + maxPrincipalBodyBytes
)

// createProvider checks the freshness of a console session, decodes the
// body of r and creates the provider. On an error, the ID of the result is
// the ID of the body, when it has one.
func (h *Handler) createProvider(
	w http.ResponseWriter, r *http.Request, caller identity.Principal,
) (session.ProviderConfig, error) {
	var none session.ProviderConfig

	if err := h.checkFreshAuth(r); err != nil {
		return none, err
	}

	var req providerCreateRequest
	if err := decodeStrictUpTo(w, r, maxProviderBodyBytes, &req, errProviderCreateBody); err != nil {
		return none, err
	}

	if req.ID == nil {
		return none, errProviderCreateBody
	}

	none.ID = *req.ID

	in, err := req.input()
	if err != nil {
		return none, withRefusedURL(req.LDAP.refusedURL(), err)
	}

	p, err := h.signIn.admin.Create(
		r.Context(),
		callerEntry(r, caller, identity.ActionServerManageSignIn),
		in,
		h.providerReach(r, caller),
	)
	if err != nil {
		return none, withRefusedURL(req.LDAP.refusedURL(), err)
	}

	return p, nil
}

// input returns the input of the new provider of req, which has an ID.
func (req *providerCreateRequest) input() (session.ProviderInput, error) {
	var none session.ProviderInput

	mode := session.ProviderMode(valueOr(req.Mode, string(session.ModeOIDC)))
	if mode == session.ModeLDAP {
		return req.directoryCreate()
	}

	if req.LDAP != nil || !req.fits(mode) {
		return none, errProviderCreateBody
	}

	if mode == session.ModeOIDC {
		if err := checkProviderIssuer(req.Issuer); err != nil {
			return none, err
		}
	}

	proxies, err := req.Header.proxies()
	if err != nil {
		return none, err
	}

	header := req.Header.orEmpty()

	return session.ProviderInput{
		ID: *req.ID, Mode: mode, Issuer: valueOr(req.Issuer, ""), DisplayName: valueOr(req.DisplayName, *req.ID),
		ClientID: valueOr(req.ClientID, ""), ClientSecret: valueOr(req.ClientSecret, ""),
		Scopes: valueOr(req.Scopes, []string{}), CASServerURL: valueOr(req.CAS.serverURL(), ""),
		CASSubjectAttribute: valueOr(req.CAS.attribute(), ""),
		HeaderPreset:        valueOr(header.Preset, ""), HeaderName: valueOr(header.Name, ""),
		HeaderIssuer: valueOr(header.Issuer, ""), HeaderAudience: valueOr(header.Audience, ""),
		HeaderKeyURL: valueOr(header.KeyURL, ""), HeaderSignerARN: valueOr(header.SignerARN, ""),
		HeaderClientID: valueOr(header.ClientID, ""), HeaderTrustedProxies: valueOr(proxies, nil),
		Directory: nil, OAuth: session.OAuthSettings{
			AuthorizationURL: valueOr(req.AuthorizationURL, ""), TokenURL: valueOr(req.TokenURL, ""),
			UserinfoURL: valueOr(req.UserinfoURL, ""), NameClaim: req.Claims.name(),
			UsernameClaim: req.Claims.username(), EmailClaim: req.Claims.email(),
		},
		AutoCreate: valueOr(req.AutoCreate, mode != session.ModeOAuth), Enabled: valueOr(req.Enabled, true),
	}, nil
}

// changeSignInProvider serves PATCH /api/server/sign-in-providers/{id}:
// it answers 200 with the changed provider.
func (h *Handler) changeSignInProvider(
	w http.ResponseWriter, r *http.Request, caller identity.Principal, _ identity.Object,
) {
	ctx := r.Context()
	id := r.PathValue("id")

	p, noneLeft, err := h.changeProvider(w, r, caller, id)
	if err != nil {
		h.failProviderChange(w, r, caller, id, err)

		return
	}

	answer := h.storedProvider(&p)
	if noneLeft {
		answer.Warnings = []string{warningNoAdministratorLeft}
	}

	h.writeJSON(ctx, w, http.StatusOK, answer)
}

// changeProvider checks the freshness of a console session, decodes the
// body of r and changes the provider id. The second result is that of
// session.ProviderAdmin.Update.
func (h *Handler) changeProvider(
	w http.ResponseWriter, r *http.Request, caller identity.Principal, id string,
) (session.ProviderConfig, bool, error) {
	if err := h.checkFreshAuth(r); err != nil {
		return session.ProviderConfig{}, false, err
	}

	var req providerChangeRequest

	if err := decodeStrictUpTo(w, r, maxProviderBodyBytes, &req, errProviderChangeBody); err != nil {
		return session.ProviderConfig{}, false, err
	}

	if req.empty() {
		return session.ProviderConfig{}, false, errProviderChangeBody
	}

	if req.checksIssuer() {
		if err := checkProviderIssuer(req.Issuer); err != nil {
			return session.ProviderConfig{}, false, err
		}
	}

	if req.Enabled != nil && !*req.Enabled {
		if err := h.checkDisableLockout(r.Context(), caller, id, req); err != nil {
			return session.ProviderConfig{}, false, err
		}
	}

	proxies, err := req.Header.proxies()
	if err != nil {
		return session.ProviderConfig{}, false, err
	}

	header := req.Header.orEmpty()

	directory, err := req.directoryChange()
	if err != nil {
		return session.ProviderConfig{}, false, withRefusedURL(req.LDAP.refusedURL(), err)
	}

	c := session.ProviderChange{
		Mode: (*session.ProviderMode)(req.Mode), Issuer: req.Issuer, DisplayName: req.DisplayName,
		ClientID: req.ClientID, ClientSecret: req.ClientSecret, Scopes: req.Scopes, OAuth: req.oauthChange(),
		CASServerURL: req.CAS.serverURL(), CASSubjectAttribute: req.CAS.attribute(),
		HeaderPreset: header.Preset, HeaderName: header.Name, HeaderIssuer: header.Issuer,
		HeaderAudience: header.Audience, HeaderKeyURL: header.KeyURL, HeaderSignerARN: header.SignerARN,
		HeaderClientID: header.ClientID, HeaderTrustedProxies: proxies,
		Directory:  directory,
		AutoCreate: req.AutoCreate, Enabled: req.Enabled, Version: *req.Version,
	}

	p, noneLeft, err := h.signIn.admin.Update(
		r.Context(), callerEntry(r, caller, identity.ActionServerManageSignIn), id, c, h.providerReach(r, caller),
	)
	if err != nil {
		return session.ProviderConfig{}, false, withRefusedURL(req.LDAP.refusedURL(), err)
	}

	return p, noneLeft, nil
}

// checkDisableLockout is checkProviderRemovalLockout for the change req of caller,
// which disables the provider id.
func (h *Handler) checkDisableLockout(
	ctx context.Context, caller identity.Principal, id string, req providerChangeRequest,
) error {
	recovery, err := h.recoveryDisable(ctx, caller, req)
	if err != nil {
		return err
	}

	if recovery {
		return h.checkProviderRemovalLockout(ctx, id, nil)
	}

	return h.checkProviderRemovalLockout(ctx, id, errProviderOnlyDamagedLeft)
}

// providerReach returns the check that a create or a change of the provider runs for
// caller when it needs the reach of its people. It is nil with no access service, and
// the store then refuses such a create or change.
func (h *Handler) providerReach(
	r *http.Request, caller identity.Principal,
) func(ctx context.Context, r principal.GroupReads, principals, groups []string) error {
	if h.access == nil {
		return nil
	}

	return h.access.ProviderRebindCheck(r.Context(), caller)
}

// directoryChange returns the change of the directory settings of req, or nil for
// none.
func (req *providerChangeRequest) directoryChange() (json.RawMessage, error) {
	if req.LDAP == nil {
		return nil, nil
	}

	return req.LDAP.change()
}

// checkProviderIssuer refuses an issuer of a request body that
// session.CheckIssuer refuses. It checks nothing for a request with no issuer.
// The error never holds the issuer, because the issuer can hold a password.
func checkProviderIssuer(issuer *string) error {
	// Defense in depth: the session layer checks the issuer of a provider
	// that it stores, and the sign-in client checks it when it connects. This
	// check stays so that the handler stops a hostile issuer at the boundary,
	// before any write and before any audit text. It does not rely on them.
	if issuer == nil {
		return nil
	}

	if err := session.CheckIssuer(*issuer); err != nil {
		return fmt.Errorf("%w: %w", session.ErrInvalidProvider, err)
	}

	return nil
}

// deleteSignInProvider serves DELETE /api/server/sign-in-providers/{id}:
// it answers 204. A provider with principals answers 409.
func (h *Handler) deleteSignInProvider(
	w http.ResponseWriter, r *http.Request, caller identity.Principal, _ identity.Object,
) {
	ctx := r.Context()
	id := r.PathValue("id")

	err := h.checkFreshAuth(r)
	if err == nil {
		err = h.checkProviderRemovalLockout(ctx, id, errProviderOnlyDamagedLeft)
	}

	if err == nil {
		err = h.signIn.admin.Delete(ctx, callerEntry(r, caller, identity.ActionServerManageSignIn), id)
	}

	if err != nil {
		h.failProviderChange(w, r, caller, id, err)

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// refusedURLError is the refusal of a request that names the directory URL url, in
// its normal form.
type refusedURLError struct {
	err error
	url string
}

func (e refusedURLError) Error() string { return e.err.Error() }

func (e refusedURLError) Unwrap() error { return e.err }

// withRefusedURL returns err with the directory URL raw of the request, for the audit
// entry. A URL that has no normal form, for example one with user information or a
// query, stays out, because it can hold a secret.
func withRefusedURL(raw *string, err error) error {
	if raw == nil {
		return err
	}

	n, normalErr := session.NormalizeDirectoryURL(*raw)
	if normalErr != nil || !session.ValidDirectoryHost(n) {
		return err
	}

	return refusedURLError{err: err, url: n}
}

// refusedURLChanges returns the audit change with the directory URL of the refusal
// err, or none.
func refusedURLChanges(err error) []audit.Change {
	refused, ok := errors.AsType[refusedURLError](err)
	if !ok {
		return nil
	}

	return []audit.Change{{
		Key: dirrebind.AuditKeyRefusedURL, Old: nil, New: refused.url, Layer: "", TakesEffect: "",
	}}
}

// refusalCode returns the error code of the answer to err. An error that the server
// does not classify answers 500, so its code is the one of an internal error.
func refusalCode(err error) string {
	p, _ := problemFor(err)

	return cmp.Or(p.Code, errcode.ServerInternal)
}

// failProviderChange writes the failure entry of a refused change of the
// provider id and answers err. The reason of the entry is the error code of the
// answer, and the entry has the directory URL of the request. The entry names an invalid ID with
// invalidProviderRef, so a request cannot put text of any length into
// the audit log.
func (h *Handler) failProviderChange(
	w http.ResponseWriter, r *http.Request, caller identity.Principal, id string, err error,
) {
	object := invalidProviderRef
	if session.ValidProviderID(id) {
		object = session.ProviderRef(id)
	}

	err = providerLockoutError(err)

	outcome, reason := audit.OutcomeFailure, refusalCode(err)
	if lockout := providerLockoutReason(err); lockout != "" {
		reason = lockout
		// The server refused the change on a rule, or could not check the
		// rule, so the entry says denied and names the rule by its error code.
		outcome = audit.OutcomeDenied
	}

	if errors.Is(err, identity.ErrDenied) {
		// The check of a create or of a change refused the caller in the transaction.
		outcome, reason = audit.OutcomeDenied, errcode.Forbidden(err)

		if missing := reachReason(err); missing != "" {
			reason = missing
		}
	}

	h.appendServerChangeWith(r, caller, serverChange{
		at: h.signIn.sessions.Now(), action: identity.ActionServerManageSignIn, object: object,
		outcome: outcome,
	}, reason, refusedURLChanges(err))
	h.writeError(r.Context(), w, err)
}

// providerLockoutError returns the refusal of the rule of a sign-in path, or
// of the rule of the last site administrator, for an error of the store, and
// err as it is for any other error. The transaction of the change applies each
// rule after the write.
func providerLockoutError(err error) error {
	switch {
	case errors.Is(err, signinpath.ErrOnlyDamagedLeft):
		return errProviderOnlyDamagedLeft
	case errors.Is(err, localuser.ErrNoSignInPath):
		return errProviderNoSignInPath
	case errors.Is(err, access.ErrLastSiteAdministrator):
		return errLastAdministratorSignIn
	case errors.Is(err, localuser.ErrSignInPathUnavailable):
		return errSignInPathUnknown
	default:
		return err
	}
}

// invalidProviderRef is the audit object of a refused change of a provider
// ID that is not valid. No valid ID holds "?", so it names no provider.
const invalidProviderRef = "sign-in-provider:?"

// storedProviderOf returns the wire form of a provider of the API.
func (h *Handler) storedProviderOf(p *session.ProviderConfig) providerResponse {
	out := providerResponse{
		CreatedAt:   optionalWireTime(p.CreatedAt),
		UpdatedAt:   optionalWireTime(p.UpdatedAt),
		ID:          p.ID,
		Source:      providerSourceAPI,
		Issuer:      p.Issuer,
		DisplayName: p.DisplayName,
		ClientID:    p.ClientID,
		Scopes:      valueOr(&p.Scopes, []string{}),
		Version:     p.Version,
		AutoCreate:  p.AutoCreate,
		Enabled:     p.Enabled,
		ClientSecretSet: len(
			p.SealedSecret,
		) > 0,
		IssuerRefused:    false,
		OffReason:        "",
		Unreadable:       append([]string{}, p.Unreadable...),
		Damage:           "",
		SettingsRefused:  false,
		Mode:             string(p.Mode),
		AuthorizationURL: "",
		TokenURL:         "",
		UserinfoURL:      "",
		Claims:           nil,
		CAS:              nil,
		Header:           headerOf(p, h.signIn.headerAllowedRanges),
		LDAP:             nil,
		Warnings:         nil,
	}

	if err := p.Validate(); err != nil {
		out.Damage = err.Error()
	}

	out.SettingsRefused = p.SettingsRefused()
	out.IssuerRefused = p.Mode == session.ModeOIDC && session.CheckIssuer(p.Issuer) != nil

	if p.Mode == session.ModeOAuth {
		out.AuthorizationURL, out.TokenURL, out.UserinfoURL = p.OAuth.AuthorizationURL, p.OAuth.TokenURL,
			p.OAuth.UserinfoURL
		out.Claims = &providerClaims{
			Name: p.OAuth.NameClaim, Username: p.OAuth.UsernameClaim,
			Email: p.OAuth.EmailClaim,
		}
	}

	if p.Mode == session.ModeCAS {
		out.CAS = &providerCAS{
			ServerURL: p.CASServerURL, SubjectAttribute: p.CASSubjectAttribute,
			AllowedRanges: nonNilRanges(h.signIn.casAllowedRanges),
		}
	}

	return out
}

// serverURL returns the server URL of the request, or nil when it has none.
func (c *providerCASChange) serverURL() *string {
	if c == nil {
		return nil
	}

	return c.ServerURL
}

// attribute returns the subject attribute of the request, or nil when it has
// none.
func (c *providerCASChange) attribute() *string {
	if c == nil {
		return nil
	}

	return c.SubjectAttribute
}

// fits reports whether req has the fields that a new provider in mode needs: a
// client ID and a client secret for the OIDC and the OAuth mode, also an issuer
// for OIDC, the cas object for CAS only, and the header object for the trusted
// header only.
func (req *providerCreateRequest) fits(mode session.ProviderMode) bool {
	if (req.CAS != nil) != (mode == session.ModeCAS) || (req.Header != nil) != (mode == session.ModeHeader) {
		return false
	}

	if mode == session.ModeCAS || mode == session.ModeHeader {
		return true
	}

	return req.ClientID != nil && req.ClientSecret != nil &&
		(mode != session.ModeOIDC || req.Issuer != nil)
}

// empty reports whether req has no version or changes nothing.
func (req *providerChangeRequest) empty() bool {
	return req.Version == nil || (req.Issuer == nil && req.DisplayName == nil && req.ClientID == nil &&
		req.ClientSecret == nil && req.Scopes == nil && req.AutoCreate == nil && req.Enabled == nil &&
		req.noMode() && req.noOAuth())
}

// noMode reports whether req changes neither the mode nor the settings of the
// CAS, LDAP and header modes.
func (req *providerChangeRequest) noMode() bool {
	return req.Mode == nil && req.LDAP.empty() && req.CAS.serverURL() == nil && req.CAS.attribute() == nil &&
		req.Header.empty()
}

// checksIssuer reports whether req keeps the mode or sets the oidc mode, so
// the issuer input must be checked.
func (req *providerChangeRequest) checksIssuer() bool {
	return req.Mode == nil || session.ProviderMode(*req.Mode) == session.ModeOIDC
}

// noOAuth reports whether req changes no OAuth setting.
func (req *providerChangeRequest) noOAuth() bool {
	return req.AuthorizationURL == nil && req.TokenURL == nil && req.UserinfoURL == nil && req.Claims == nil
}

// oauthChange returns the change of the OAuth settings of req.
func (req *providerChangeRequest) oauthChange() session.OAuthChange {
	c := session.OAuthChange{
		AuthorizationURL: req.AuthorizationURL, TokenURL: req.TokenURL, UserinfoURL: req.UserinfoURL,
		NameClaim: nil, UsernameClaim: nil, EmailClaim: nil,
	}

	if req.Claims != nil {
		c.NameClaim, c.UsernameClaim, c.EmailClaim = req.Claims.Name, req.Claims.Username, req.Claims.Email
	}

	return c
}

// name returns the name claim of c, or "" when c or the claim is absent.
func (c *providerClaimsChange) name() string {
	if c == nil {
		return ""
	}

	return valueOr(c.Name, "")
}

// username returns the username claim of c, or "".
func (c *providerClaimsChange) username() string {
	if c == nil {
		return ""
	}

	return valueOr(c.Username, "")
}

// email returns the email claim of c, or "".
func (c *providerClaimsChange) email() string {
	if c == nil {
		return ""
	}

	return valueOr(c.Email, "")
}

// staticProviderOf returns the wire form of a provider of the
// configuration of the server.
func staticProviderOf(p SignInProvider, off ProviderOffReason) providerResponse {
	return providerResponse{
		CreatedAt:        nil,
		UpdatedAt:        nil,
		ID:               p.ID,
		Source:           providerSourceStatic,
		Issuer:           publicIssuer(p.Issuer),
		DisplayName:      p.DisplayName,
		ClientID:         p.ClientID,
		Scopes:           nonNilRanges(p.Scopes),
		Version:          0,
		AutoCreate:       p.AutoCreate,
		Enabled:          off == ProviderOn,
		ClientSecretSet:  true,
		IssuerRefused:    false,
		OffReason:        string(off),
		Unreadable:       []string{},
		Damage:           "",
		SettingsRefused:  false,
		Mode:             string(session.ModeOIDC),
		AuthorizationURL: "",
		TokenURL:         "",
		UserinfoURL:      "",
		Claims:           nil,
		CAS:              nil,
		Header:           nil,
		LDAP:             nil,
		Warnings:         nil,
	}
}

// publicIssuer returns issuer as the list of the providers shows it: the URL
// with no user information, query or fragment. Defense in depth: the server
// refuses an issuer with user information, and this function
// stays so that a new way to set an issuer cannot put a credential in an
// answer. An issuer that does not parse, has no host, or has a scheme other
// than https or http shows as empty. The scheme check does not rely on the
// check of the CLI (CheckURL) or on the check of the OAuth issuer
// (validate). The path keeps its escaped form, so that an encoded CR or LF
// stays encoded in the answer.
func publicIssuer(issuer string) string {
	u, err := url.Parse(issuer)
	if err != nil || u.Host == "" {
		return ""
	}

	if u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}

	return u.Scheme + "://" + u.Host + u.EscapedPath()
}

// classifyProviders maps the sign-in provider errors to their status and
// message.
func classifyProviders(err error) (failure, bool) {
	switch {
	case errors.Is(err, session.ErrDirectoryURLFixed):
		return failCoded(http.StatusConflict, err.Error(), errcode.ProviderDirectoryFixed), true
	case errors.Is(err, session.ErrDirectoryPassword):
		return failCoded(http.StatusConflict, err.Error(), errcode.ProviderPasswordOtherDirectory), true
	case errors.Is(err, session.ErrDirectoryInUse):
		return failCoded(http.StatusConflict, err.Error(), errcode.ProviderDirectoryInUse), true
	case errors.Is(err, dirrebind.ErrSubjectFixed), errors.Is(err, session.ErrDirectorySubjectFixed):
		return failCoded(http.StatusConflict, err.Error(), errcode.ProviderSubjectFixed), true
	case errors.Is(err, dirrebind.ErrNotDirectory):
		return failCoded(http.StatusConflict, err.Error(), errcode.ProviderNotDirectory), true
	case errors.Is(err, session.ErrProviderHasPeople), errors.Is(err, session.ErrBindingLost):
		return failCoded(http.StatusConflict, err.Error(), errcode.ProviderHasPeople), true
	case errors.Is(err, session.ErrProviderNotFound):
		return failCoded(http.StatusNotFound, "sign-in provider not found", errcode.ProviderNotFound), true
	case errors.Is(err, secret.ErrKeyNotConfigured):
		return failCoded(http.StatusConflict, secret.ErrKeyNotConfigured.Error(), errcode.SecretKeyNotConfigured), true
	default:
		if f, ok := classifyProviderRequest(err); ok {
			return f, true
		}

		return classifyProviderConflict(err)
	}
}

// classifyProviderRequest maps the sign-in provider errors that are a request
// that the server refuses.
func classifyProviderRequest(err error) (failure, bool) {
	switch {
	case errors.Is(err, errProviderRebindBody),
		errors.Is(err, session.ErrDirectorySubject),
		errors.Is(err, dirrebind.ErrSubjectMissing):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.ProviderRebindInvalid), true
	case errors.Is(err, session.ErrDirectoryURL):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.ProviderDirectoryURLInvalid), true
	case errors.Is(err, dirrebind.ErrReason), errors.Is(err, audit.ErrInvalidReason):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.AuditReasonInvalid), true
	case errors.Is(err, errProviderCreateBody),
		errors.Is(err, errProviderChangeBody),
		errors.Is(err, errProviderLDAPBody),
		errors.Is(err, session.ErrInvalidProvider):
		return failCoded(http.StatusBadRequest, err.Error(), errcode.ProviderInvalid), true
	}

	return fail(0, ""), false
}

// classifyProviderConflict maps the sign-in provider errors that are a conflict with
// the stored provider or with the configuration.
func classifyProviderConflict(err error) (failure, bool) {
	switch {
	case errors.Is(err, session.ErrProviderStatic):
		return failCoded(http.StatusConflict, err.Error(), errcode.ProviderStatic), true
	case errors.Is(err, session.ErrProviderInUse):
		return failCoded(http.StatusConflict, err.Error(), errcode.ProviderInUse), true
	case errors.Is(err, session.ErrIssuerChanged):
		return failCoded(http.StatusConflict, err.Error(), errcode.ProviderIssuerChanged), true
	case errors.Is(err, session.ErrProviderChanged):
		return failCoded(http.StatusConflict, err.Error(), errcode.ProviderChanged), true
	case errors.Is(err, session.ErrProviderExists):
		return failCoded(http.StatusConflict, err.Error(), errcode.ProviderExists), true
	default:
		return fail(0, ""), false
	}
}

// valueOr returns *v, or fallback for nil.
func valueOr[T any](v *T, fallback T) T {
	if v == nil {
		return fallback
	}

	return *v
}
