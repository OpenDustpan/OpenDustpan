package runnerpools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// Scope names how a route is protected. Every route declares one explicitly
// and the route test enforces the meaning of each value.
type Scope int

const (
	// ScopeAuthorized needs a signed-in principal and the Authorizer to allow
	// the actions of the route on the namespace of the path.
	ScopeAuthorized Scope = iota + 1
)

// Route declares one endpoint: its ServeMux pattern, how it is protected,
// the actions it needs and how to serve it. NewHandler registers every route
// from the table that buildRoutes returns, so a route without a row is never
// served.
//
// A route runs the checks in this order:
//
//  1. The credential is authenticated. A request without a valid credential
//     answers 401, a session that fails the CSRF check or comes from
//     another site answers 403, and too many failed sign-ins answer 429.
//  2. The client address is checked against the IP allowlist of the namespace
//     of the path. A refused address answers 403.
//  3. The namespace of the path is read. An unknown namespace answers 404.
//  4. identity.ActionNamespaceRead on the namespace. A refusal answers 404,
//     the answer of an unknown namespace, so a caller learns nothing about a
//     namespace that it cannot read. This read check applies the IP allowlist
//     a second time, and an allowlist refusal there keeps its 403: it is not
//     mapped to 404.
//  5. Actions on the namespace of the path. A refusal answers 403.
type Route struct {
	// Method is the HTTP method, for example GET.
	Method string
	// Path is the ServeMux path pattern.
	Path string
	// Scope names how the route is protected.
	Scope Scope
	// Actions lists the actions that the route needs.
	Actions []identity.Action
	// Serve handles the request after the wrapper has enforced the row.
	Serve routeHandler
}

// Path patterns of the management API.
const (
	poolsPath       = "/api/dustpan/v1/namespaces/{namespace}/runner-pools"
	poolPath        = poolsPath + "/{pool}"
	joinTokensPath  = poolPath + "/join-tokens"
	joinTokenPath   = joinTokensPath + "/{id}/revoke"
	poolRunnersPath = poolPath + "/runners"
	drainPath       = "/api/dustpan/v1/namespaces/{namespace}/runners/{runner}/drain"
	retirePath      = "/api/dustpan/v1/namespaces/{namespace}/runners/{runner}/retire"
)

// buildRoutes returns the route table. It is the single source of the
// patterns that NewHandler registers and of what each pattern enforces.
func (h *Handler) buildRoutes() []Route {
	return append(h.managementRoutes(), h.proxySettingsRoutes()...)
}

// managementRoutes returns the routes of the management API.
func (h *Handler) managementRoutes() []Route {
	read := []identity.Action{identity.ActionNamespaceReadRunners}
	manage := []identity.Action{identity.ActionNamespaceManageRunners}

	return []Route{
		{Method: http.MethodGet, Path: poolsPath, Scope: ScopeAuthorized, Actions: read, Serve: h.listPools},
		{Method: http.MethodPost, Path: poolsPath, Scope: ScopeAuthorized, Actions: manage, Serve: h.createPool},
		{Method: http.MethodGet, Path: poolPath, Scope: ScopeAuthorized, Actions: read, Serve: h.getPool},
		{Method: http.MethodPatch, Path: poolPath, Scope: ScopeAuthorized, Actions: manage, Serve: h.updatePool},
		{Method: http.MethodDelete, Path: poolPath, Scope: ScopeAuthorized, Actions: manage, Serve: h.deletePool},
		{Method: http.MethodGet, Path: joinTokensPath, Scope: ScopeAuthorized, Actions: read, Serve: h.listJoinTokens},
		{
			Method:  http.MethodPost,
			Path:    joinTokensPath,
			Scope:   ScopeAuthorized,
			Actions: manage,
			Serve:   h.createJoinToken,
		},
		{
			Method:  http.MethodPost,
			Path:    joinTokenPath,
			Scope:   ScopeAuthorized,
			Actions: manage,
			Serve:   h.revokeJoinToken,
		},
		{Method: http.MethodGet, Path: poolRunnersPath, Scope: ScopeAuthorized, Actions: read, Serve: h.listRunners},
		{Method: http.MethodPost, Path: drainPath, Scope: ScopeAuthorized, Actions: manage, Serve: h.drainRunner},
		{Method: http.MethodPost, Path: retirePath, Scope: ScopeAuthorized, Actions: manage, Serve: h.retireRunner},
	}
}

// maxAdminBody bounds the body of a request to the management API.
const maxAdminBody = 64 << 10

// call is the checked request that a route handler gets. It holds the
// principal, the namespace of the path and the body, which is read once.
type call struct {
	principal identity.Principal
	ns        namespace.Namespace
	body      []byte
}

// routeHandler serves a route after the registration wrapper has
// authenticated and authorized it.
type routeHandler func(w http.ResponseWriter, r *http.Request, c *call)

// enforce wraps one route table row: it authenticates, runs the checks of
// its scope, and only then runs the handler.
func (h *Handler) enforce(rt Route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		c := new(call)

		var err error

		if rt.Scope == ScopeAuthorized {
			r, err = h.checkAuthorized(r, rt, c)
		} else {
			err = fmt.Errorf("%w: route %s has no scope", errNotFound, rt.Path)
		}

		if err != nil {
			h.writeError(ctx, w, rt.Scope, err)

			return
		}

		if rt.takesKey() && idempotent.Present(r) {
			h.keyedControl(w, r, rt, c)
			return
		}

		rt.Serve(w, r, c)
	}
}

// checkAuthorized authenticates the principal, finds the namespace of the
// path, and checks the actions of route. It returns the request, which holds
// the session mark of a request that the console cookie signed in.
func (h *Handler) checkAuthorized(r *http.Request, rt Route, c *call) (*http.Request, error) {
	ctx := r.Context()

	p, caller, err := h.authenticate(r)
	if err != nil {
		return r, err
	}

	r = r.WithContext(route.WithCaller(ctx, caller))

	if addrErr := h.checkAddress(ctx, r, p); addrErr != nil {
		return r, addrErr
	}

	ns, err := h.namespaces.Get(ctx, namespace.Name(r.PathValue("namespace")))
	if errors.Is(err, namespace.ErrNotFound) {
		return r, errNotFound
	}

	if err != nil {
		return r, fmt.Errorf("get namespace: %w", err)
	}

	obj := identity.NamespaceObject(ns.Name)

	g := route.Guard{Tokens: nil, Sessions: nil, Refusals: h.guard, Addresses: h.addresses}
	checks := route.Checks{Namespace: obj, Reads: nil, Actions: rt.Actions, NotFound: errNotFound, RequireAction: true}
	if authErr := g.AuthorizeObject(ctx, r, p, obj, checks); authErr != nil {
		return r, authErr
	}

	body, err := readBody(r, maxAdminBody)
	if err != nil {
		return r, err
	}

	c.principal, c.ns, c.body = p, ns, body

	return r, nil
}

// checkAddress refuses a client address that is outside the IP allowlist of
// the namespace in the path of r, with the check that the other APIs share. It
// runs before the lookup, so the answer to a refused address does not tell
// whether the object exists.
//
// Defense in depth: AuthorizeObject checks the allowlist again on the found
// namespace. This check stays so that the order of the lookup never decides
// the answer.
func (h *Handler) checkAddress(ctx context.Context, r *http.Request, p identity.Principal) error {
	g := route.Guard{Tokens: nil, Sessions: nil, Refusals: h.guard, Addresses: h.addresses}

	return g.CheckAddress(ctx, r, p)
}

// authenticate resolves the "Authorization: token <t>" or the
// "Authorization: Bearer <t>" header to a principal. A request with no
// Authorization header uses the console session cookie, and the caller is
// its session, nil for a token.
func (h *Handler) authenticate(r *http.Request) (identity.Principal, *sessionauth.Caller, error) {
	header := apidesc.Header(r, "Authorization")
	if header == "" {
		p, caller, err := h.sessions.Authenticate(r)
		if err != nil {
			return identity.Principal{}, nil, err
		}

		return p, &caller, nil
	}

	raw, ok := strings.CutPrefix(header, tokenScheme)
	if !ok {
		raw, ok = strings.CutPrefix(header, bearerScheme)
	}

	if !ok || raw == "" {
		return identity.Principal{}, nil, identity.ErrUnauthenticated
	}

	p, err := h.authn.AuthenticateToken(r.Context(), raw)

	return p, nil, err
}

// readBody reads the body of r up to limit bytes. A longer body is an
// invalid request.
func readBody(r *http.Request, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read body: %w", err)
	}

	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%w: the body has more than %d bytes", errBadBody, limit)
	}

	return body, nil
}

func (rt Route) takesKey() bool {
	_, ok := keySpecs()[rt.Method+" "+rt.Path]

	return ok
}

// keySpec says how a route serves a request with the Idempotency-Key header.
type keySpec struct {
	// build makes the answer to store from the result of the write.
	build func(result any) (idempotency.Answer, error)
	// secretID is set when the answer holds a secret. The record then keeps
	// the ID that it returns in place of the answer.
	secretID func(result any) string
	// reducing says that the route only reduces access: it is on the list of
	// reducing routes.
	reducing bool
	// onRunner says that the path names a runner.
	onRunner bool
}

// keySpecs returns the routes that take the Idempotency-Key header, by the
// pattern of the route.
func keySpecs() map[string]keySpec {
	return map[string]keySpec{
		apidesc.Pattern(http.MethodPost, poolsPath): {
			build: poolAnswer(http.StatusCreated), secretID: nil, reducing: false, onRunner: false,
		},
		apidesc.Pattern(http.MethodPatch, poolPath): {
			build: poolAnswer(http.StatusOK), secretID: nil, reducing: false, onRunner: false,
		},
		apidesc.Pattern(http.MethodDelete, poolPath): {
			build: emptyAnswer, secretID: nil, reducing: false, onRunner: false,
		},
		apidesc.Pattern(http.MethodPost, joinTokensPath): {
			build: joinTokenAnswer, secretID: joinTokenID, reducing: false, onRunner: false,
		},
		apidesc.Pattern(http.MethodPost, joinTokenPath): {
			build: emptyAnswer, secretID: nil, reducing: true, onRunner: false,
		},
		apidesc.Pattern(http.MethodPost, drainPath): {
			build: emptyAnswer, secretID: nil, reducing: false, onRunner: true,
		},
		apidesc.Pattern(http.MethodPost, retirePath): {
			build: emptyAnswer, secretID: nil, reducing: true, onRunner: true,
		},
	}
}

// errStoreResult reports a store that passed a result of another type to the
// function that makes the answer to store.
var errStoreResult = errors.New("the store passed a result of another type")

// emptyAnswer makes the answer of a write that answers 204 with no body.
func emptyAnswer(any) (idempotency.Answer, error) {
	return idempotency.Answer{Status: http.StatusNoContent, Headers: nil, Body: nil}, nil
}

// poolAnswer returns the function that makes the answer of a pool create or a
// pool change. The body is the one that writeJSON sends. A pool holds no
// secret: Helper names a program of the runner.
func poolAnswer(status int) func(result any) (idempotency.Answer, error) {
	return func(result any) (idempotency.Answer, error) {
		p, ok := result.(runner.Pool)
		if !ok {
			return idempotency.Answer{}, errStoreResult
		}

		var body bytes.Buffer
		if err := json.NewEncoder(&body).Encode(poolOut(&p)); err != nil {
			return idempotency.Answer{}, fmt.Errorf("encode pool: %w", err)
		}

		return idempotency.Answer{
			Status: status, Headers: map[string]string{"Content-Type": "application/json"}, Body: body.Bytes(),
		}, nil
	}
}

// joinTokenAnswer makes the answer of a join token create. It holds the status
// only, because the answer to send holds the secret, which the server never
// keeps.
//
// Defense in depth: the middleware also drops the body of a route with a
// secretID. This function does not rely on that.
func joinTokenAnswer(result any) (idempotency.Answer, error) {
	if _, ok := result.(runner.JoinToken); !ok {
		return idempotency.Answer{}, errStoreResult
	}

	return idempotency.Answer{Status: http.StatusCreated, Headers: nil, Body: nil}, nil
}

// joinTokenID returns the ID of the join token that the write made.
func joinTokenID(result any) string {
	t, ok := result.(runner.JoinToken)
	if !ok {
		return ""
	}

	return t.ID
}

// keyedControl serves a request with the Idempotency-Key header, after
// authorization. The key of the record holds the principal and the path, which
// names the namespace.
//
// Defense in depth: it checks that the namespace is writable and, when the path
// names a runner, the membership of the runner. It does so before a replay,
// which reaches no store write. The first request does not rely on these
// checks: the handler of the route finds the object again, and the store checks
// the fence and the namespace of the object in the transaction of the write.
//
// It does not look for the pool of the path: a replay of a delete or a rename
// must give the first answer, and the pool or its old name is gone then.
func (h *Handler) keyedControl(w http.ResponseWriter, r *http.Request, rt Route, c *call) {
	ctx := r.Context()
	spec := keySpecs()[rt.Method+" "+rt.Path]

	if h.idem == nil {
		h.writeError(ctx, w, rt.Scope, problem.BadRequest(errcode.RequestIdempotencyKeyUnsupported,
			"this route does not take the Idempotency-Key header: send the request without it"))

		return
	}

	if spec.onRunner {
		if _, err := h.resolveRunner(r, c); err != nil {
			h.writeError(ctx, w, rt.Scope, err)

			return
		}
	}

	if _, err := h.writable(r, c); err != nil {
		h.writeError(ctx, w, rt.Scope, err)

		return
	}

	handle := h.idem.Handle
	if spec.reducing {
		handle = h.idem.HandleReducing
	}

	// checkAuthorized already read the bounded body. Hash those same bytes.
	r.Body = io.NopCloser(bytes.NewReader(c.body))

	err := handle(w, r, idempotent.Call{
		Principal: c.principal.Subject, Required: false, SecretAnswer: spec.secretID, Build: spec.build,
		Serve: func(w http.ResponseWriter, r *http.Request) { rt.Serve(w, r, c) },
	})
	if err != nil {
		h.writeError(ctx, w, rt.Scope, err)
	}
}
