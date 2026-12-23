package server

import (
	"context"
	"errors"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/consolesignin"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/installation"
	"opendustpan.org/opendustpan/pkg/session"
)

// capabilitiesPath is the route of the capabilities document.
const capabilitiesPath = "/api/dustpan/v1/capabilities"

// AuditSinkMaxLagSeconds is the oldest pending age allowed by readiness, in seconds.
const AuditSinkMaxLagSeconds = 300

// apiVersion is the version of the tool-neutral API that this server speaks.
const apiVersion = "v1"

// capabilitiesResponse is the capabilities document on the wire. A caller
// with no sign-in gets APIVersion only, so a client can check the version
// before a person signs in. All other fields need a
// signed-in caller with the action caller:read on the caller.
//
// Contract: never remove or rename these fields.
type capabilitiesResponse struct {
	AuditSinkMaxLagSeconds int                  `json:"auditSinkMaxLagSeconds,omitempty"`
	APIVersion             string               `json:"apiVersion"`
	InstallationKind       string               `json:"installationKind,omitempty"`
	StateWriteGates        *stateWriteGatesBody `json:"stateWriteGates,omitempty"`
	ConsoleSignIn          *consoleSignInBody   `json:"consoleSignIn,omitempty"`
}

// consoleSignInBody is the effective value of the console sign-in on the
// wire: whether the installation has one, and the condition that decides it.
// Without a console sign-in, a change of a setting that reduces security
// needs no fresh step.
type consoleSignInBody struct {
	Configured bool                    `json:"configured"`
	Condition  consolesignin.Condition `json:"condition"`
}

// stateWriteGatesBody is the effective value of the state.write gates on the
// wire: the mode on or off, the reason, the write paths that the gates check
// and the write paths that they do not check. The gates are off only when the
// store keeps no gates.
type stateWriteGatesBody struct {
	Mode      stategate.Mode        `json:"mode"`
	Reason    string                `json:"reason"`
	Checked   []stategate.WritePath `json:"checked"`
	Unchecked []stategate.WritePath `json:"unchecked"`
}

// capabilitiesRoutes returns the row of the capabilities document.
func (h *Handler) capabilitiesRoutes() []Route {
	return []Route{
		{
			Method: http.MethodGet, Path: capabilitiesPath, Scope: ScopePublic, Actions: nil, Resolve: nil,
			ActionsFor: nil, OpaqueDenial: false, Serve: h.capabilities,
		},
	}
}

// capabilities answers the capabilities document. The route is public, so
// it never answers an error for a missing or a wrong credential: such a
// caller gets the document with no installation kind. A request of a break-glass
// session whose audit entry cannot be written answers 503, as on every route.
func (h *Handler) capabilities(w http.ResponseWriter, r *http.Request, _ identity.Principal, _ identity.Object) {
	ctx := r.Context()
	doc := capabilitiesResponse{
		APIVersion: apiVersion, InstallationKind: "", StateWriteGates: nil,
		AuditSinkMaxLagSeconds: 0, ConsoleSignIn: nil,
	}

	mayRead, err := h.mayReadCaller(r)
	if err != nil {
		h.writeError(ctx, w, err)

		return
	}

	if mayRead {
		doc.InstallationKind = h.installationKind().String()
		doc.ConsoleSignIn = &consoleSignInBody{Configured: h.signIn != nil, Condition: h.consoleSignIn}

		if h.auditSinks != nil {
			doc.AuditSinkMaxLagSeconds = AuditSinkMaxLagSeconds
		}

		if h.stateWrite.Mode != "" {
			doc.StateWriteGates = &stateWriteGatesBody{
				Mode: h.stateWrite.Mode, Reason: h.stateWrite.Reason,
				Checked: nonNilPaths(h.stateWrite.Checked), Unchecked: nonNilPaths(h.stateWrite.Unchecked),
			}
		}
	}

	h.writeJSON(ctx, w, http.StatusOK, doc)
}

// installationKind returns the kind of the installation: production when the
// wiring set none.
func (h *Handler) installationKind() installation.Kind {
	if h.kind == "" {
		return installation.KindProduction
	}

	return h.kind
}

// mayReadCaller reports whether r carries a credential that
// authenticates and that holds caller:read on the caller. Its only error wraps
// session.ErrRequestUnrecorded.
func (h *Handler) mayReadCaller(r *http.Request) (bool, error) {
	p, caller, err := h.authenticate(r, ScopePublic)
	if err != nil {
		return false, unrecorded(err)
	}

	ctx := withPrincipal(r.Context(), p)
	if caller != nil {
		ctx = context.WithValue(ctx, sessionKey{}, *caller)
	}

	return h.authz.Authorize(ctx, p, identity.ActionCallerRead, identity.CallerObject()) == nil, nil
}

// unrecorded returns err when it wraps session.ErrRequestUnrecorded, and nil for
// another failure: a wrong credential gets the public document.
func unrecorded(err error) error {
	if errors.Is(err, session.ErrRequestUnrecorded) {
		return err
	}

	return nil
}

// nonNilPaths returns paths, or an empty list for nil, so that the document holds
// a list and never null.
func nonNilPaths(paths []stategate.WritePath) []stategate.WritePath {
	if paths == nil {
		return []stategate.WritePath{}
	}

	return paths
}
