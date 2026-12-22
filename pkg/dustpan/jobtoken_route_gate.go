package dustpan

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/jobunits"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// jobTokenRoutes returns the patterns of the routes that a job token may call:
// the routes that the Pulumi CLI and OpenTofu call in a run, the claims of a
// workspace, the shared outputs of a unit and the document of the own job. The
// server refuses every other route to a job token, so a new route is closed to it
// until a change adds the pattern here.
//
// An entry gives no right. The list of actions of the phase, the unit of the job
// and the grants of the person who started the job decide each request too.
//
// docs/guides/job-token-routes.md lists the same routes for users.
func jobTokenRoutes() []string {
	const (
		stack     = "/api/stacks/{namespace}/{project}/{stack}"
		update    = stack + "/update/{update}"
		workspace = "/api/v2/workspaces/{id}"
		version   = "/api/v2/state-versions/{state_version_id}"
		backend   = "/tofu/state/{namespace}/{workspace}"
		claims    = "/runner/v1/workspaces/{id}/claims"
		ns        = "/api/dustpan/v1/namespaces/{namespace}"
	)

	return []string{
		// The start of the CLIs. The first three and the last two need no
		// credential, but a CLI can send its token to them.
		"GET /api/capabilities",
		"GET /api/v2/ping",
		"GET /.well-known/terraform.json",
		"GET /api/user",
		"GET /api/user/organizations/default",
		"GET /api/v2/organizations/{organization}/entitlement-set",
		"GET /api/dustpan/v1/capabilities",
		"GET /api/dustpan/v1/openapi.json",

		// The Pulumi CLI.
		"GET " + stack,
		"GET " + stack + "/export",
		"GET " + update,
		"POST " + stack + "/encrypt",
		"POST " + stack + "/batch-encrypt",
		"POST " + stack + "/decrypt",
		"POST " + stack + "/batch-decrypt",
		"POST " + stack + "/decrypt/log-decryption",
		"POST " + stack + "/decrypt/log-batch-decryption",
		"POST " + stack + "/import",
		"POST " + stack + "/preview",
		"POST " + stack + "/update",
		"POST " + stack + "/refresh",
		"POST " + stack + "/destroy",
		"POST " + update,
		"POST " + update + "/cancel",
		"POST " + update + "/complete",
		"POST " + update + "/events/batch",
		"POST " + update + "/renew_lease",
		"PATCH " + update + "/checkpoint",
		"PATCH " + update + "/checkpointdelta",
		"PATCH " + update + "/checkpointverbatim",
		"PATCH " + update + "/journalentries",

		// OpenTofu with a cloud block.
		"GET /api/v2/organizations/{organization}/workspaces/{workspace}",
		"GET " + workspace,
		"GET " + workspace + "/current-state-version",
		"GET " + workspace + "/current-state-version-outputs",
		"GET " + version,
		"GET " + version + "/download",
		"GET /api/v2/state-version-outputs/{output_id}",
		"POST " + workspace + "/actions/lock",
		"POST " + workspace + "/actions/unlock",
		"POST " + workspace + "/state-versions",
		"PUT /api/v2/state-uploads/{id}/{token}",
		"PUT /api/v2/json-state-uploads/{id}/{token}",

		// OpenTofu with an http backend.
		"GET " + backend,
		"POST " + backend,
		"LOCK " + backend,
		"UNLOCK " + backend,

		// The job itself.
		"GET " + claims,
		"POST " + claims,
		"GET " + ns + "/units/{unit_id}/outputs",
		"GET " + ns + "/jobs/{job_id}",
	}
}

// jobTokenRouteText is the answer to a job token on the route name, which is not on
// the list. It has the pattern of the route and never its path, because a path can
// hold a secret. It names no job and no unit.
func jobTokenRouteText(method, name string) string {
	if name == unknownRoute {
		return "the server has no such route for a job token. Use a route that docs/guides/job-token-routes.md lists."
	}

	text := "a job token cannot call the route " + name + ". Use a route that docs/guides/job-token-routes.md lists"

	if method == http.MethodGet || method == http.MethodHead {
		return text + ", or call it with an access token."
	}

	return text + ". To manage OpenDustpan from a job, call it with an access token that has its own grants."
}

// jobTokenRouteAction is the action of the audit entry of such a refusal.
const jobTokenRouteAction identity.Action = "caller:use-route"

// jobRouteList matches a request against the routes of a job token. It uses a
// ServeMux, so it reads a path as the routers of the server do.
type jobRouteList struct {
	mux *http.ServeMux
}

// newJobRouteList returns the list of patterns.
func newJobRouteList(patterns []string) jobRouteList {
	mux := http.NewServeMux()
	for _, pattern := range patterns {
		mux.Handle(pattern, http.NotFoundHandler())
	}

	return jobRouteList{mux: mux}
}

// holds reports whether the list has the route of r. The zero list has no route.
func (l jobRouteList) holds(r *http.Request) bool { return l.pattern(r) != "" }

// pattern returns the pattern of the list that matches r, or the empty string.
func (l jobRouteList) pattern(r *http.Request) string {
	if l.mux == nil {
		return ""
	}

	_, pattern := l.mux.Handler(r)

	return pattern
}

// jobRouteKey is the context key of the mark of a route on the list.
type jobRouteKey struct{}

// mark returns r with a mark in its context when the list has its route. The mark
// says nothing about the caller.
func (l jobRouteList) mark(r *http.Request) *http.Request {
	if !l.holds(r) {
		return r
	}

	return r.WithContext(context.WithValue(r.Context(), jobRouteKey{}, true))
}

// onJobRoute reports whether ctx is of a request on a route of the list.
func onJobRoute(ctx context.Context) bool {
	marked, ok := ctx.Value(jobRouteKey{}).(bool)

	return ok && marked
}

// jobRouteGate refuses a job token on each route that is not on the list, before
// the handler of the route runs. It writes one denied audit entry, within the
// bound of the shared limiter.
type jobRouteGate struct {
	guard  *refusal.Recorder
	units  *jobunits.Service
	logger *slog.Logger
	routes jobRouteList
	// marked is the list that jobRouteRule reads through the mark of a request.
	marked jobRouteList
	// known has one list for each adapter, with all its routes. It gives the name
	// of a refused route.
	known []jobRouteList
}

// gatedRoutes builds the handlers of the server with the gate of the routes of a job
// token.
func gatedRoutes(a adapters, cfg *settings, svc services, observed *metrics.ServerMetrics) (routeHandlers, error) {
	gate, err := newJobRouteGate(
		cfg, a.routeSources(), svc.namespaces, func() { observed.IncAuditAppendFailure() },
	)
	if err != nil {
		return routeHandlers{}, err
	}

	a.jobRoutes = gate

	return routes(a, cfg, observed)
}

// closedJobRouteGate returns the gate of a server under construction. It closes every
// route to a job token.
func closedJobRouteGate(logger *slog.Logger) jobRouteGate {
	return jobRouteGate{
		guard:  nil,
		units:  nil,
		logger: logger,
		routes: jobRouteList{mux: nil},
		marked: jobRouteList{mux: nil},
		known:  nil,
	}
}

// newJobRouteGate returns the gate of the routes in sources.
func newJobRouteGate(
	cfg *settings, sources []routeSource, namespaces refusal.Namespaces, onFailure func(),
) (jobRouteGate, error) {
	gate := jobRouteGate{
		guard: nil, units: nil, logger: cfg.logger, routes: newJobRouteList(cfg.jobTokenGateRoutes),
		marked: newJobRouteList(cfg.jobTokenRoutes),
		known:  make([]jobRouteList, 0, len(sources)),
	}

	// The adapters have a router each, so two patterns of different adapters can
	// overlap. One list for all would then stop the start of the server.
	for _, source := range sources {
		gate.known = append(gate.known, newJobRouteList(source.patterns))
	}

	_, units, err := jobTokenPorts(cfg)
	if err != nil {
		return jobRouteGate{}, err
	}

	entries, err := auditStoreOf(cfg)
	if err != nil {
		return jobRouteGate{}, err
	}

	guard, err := refusal.New(nil, entries, namespaces, cfg.logger, onFailure)
	if err != nil {
		return jobRouteGate{}, fmt.Errorf("job token route recorder: %w", err)
	}

	gate.units, gate.guard = units, guard.WithLimiter(cfg.denialLimiter).WithSurface("job-token")

	return gate, nil
}

// refuses answers 403 and reports true when p claims to be a job token and the
// route of r is not on the list.
//
// Defense in depth: jobRouteRule refuses each action on such a route too. This
// gate does not rely on it, so a handler that checks no action stays closed.
func (g jobRouteGate) refuses(w http.ResponseWriter, r *http.Request, p identity.Principal) bool {
	if !p.ClaimsJob() || g.routes.holds(r) {
		return false
	}

	ctx := r.Context()
	name := g.nameOf(r)

	if g.guard != nil {
		// The entry names the pattern and never the path, because a path can hold
		// a secret, for example the token of a download. The code of the hint is
		// from the same pattern, so the refusals on one route do not hide those on
		// another one.
		named := r.Clone(ctx)
		named.Pattern = name

		g.guard.RecordKeyed(ctx, named, p, refusal.Denial{
			Action: jobTokenRouteAction, Object: g.objectOf(ctx, p),
			Reason: "the route is not on the list of a job token", ReasonWithin: nil, Window: 0,
		}, refusal.KeyHint{Code: routeCode(name), ByClient: false})
	}

	// No router ran, so the request log and the metrics take the route from here.
	if name != unknownRoute {
		r.Pattern = name
	}

	g.answer(w, r, jobTokenRouteText(r.Method, name))

	return true
}

// answer writes 403 with text in the shape of the errors of the called API.
func (g jobRouteGate) answer(w http.ResponseWriter, r *http.Request, text string) {
	if !strings.HasPrefix(r.URL.Path, tfeAPIPrefix) {
		writer := problem.Writer{Logger: g.logger, KeepDenied: nil, Classify: nil}
		writer.WriteProblem(r.Context(), w, problem.New(http.StatusForbidden, errcode.AccessDenied, text))

		return
	}

	// OpenTofu shows the text of a refusal only from a JSON:API document.
	w.Header().Set("Content-Type", "application/vnd.api+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)

	doc := maintenanceTFEDocument{Errors: []maintenanceTFEError{{
		Status: strconv.Itoa(http.StatusForbidden), Code: errcode.AccessDenied, Title: "forbidden", Detail: text,
	}}}
	if err := json.NewEncoder(w).Encode(doc); err != nil {
		g.logger.WarnContext(r.Context(), "write job token refusal failed", slog.String("error", err.Error()))
	}
}

// tfeAPIPrefix is the prefix of the TFE-compatible API.
const tfeAPIPrefix = "/api/v2/"

// routeCode returns a short code for the route name. The limiter of the denied
// entries cuts a long code, and many patterns share a long start.
func routeCode(name string) string {
	sum := sha256.Sum256([]byte(name))

	return "route-" + hex.EncodeToString(sum[:routeCodeBytes])
}

// routeCodeBytes is the length of the part of the hash in a routeCode.
const routeCodeBytes = 16

// unknownRoute names a request that no adapter has a route for.
const unknownRoute = "an unknown route"

// nameOf returns the pattern of the route of r.
func (g jobRouteGate) nameOf(r *http.Request) string {
	for _, list := range g.known {
		if pattern := list.pattern(r); pattern != "" {
			return pattern
		}
	}

	return unknownRoute
}

// objectOf returns the unit of the job of p, so that the entry is in the log of
// its namespace. It returns the caller object when it cannot read the unit.
func (g jobRouteGate) objectOf(ctx context.Context, p identity.Principal) identity.Object {
	if g.units == nil || p.JobTokenID() == "" {
		return identity.CallerObject()
	}

	unit, err := g.units.UnitOfJob(ctx, p.JobTokenID())
	if err != nil {
		return identity.CallerObject()
	}

	return unit.Object()
}

// errJobTokenRoute is the refusal of jobRouteRule. It wraps identity.ErrDenied.
var errJobTokenRoute = fmt.Errorf("%w: the route is not on the list of a job token", identity.ErrDenied)

// jobRouteRule refuses every action of a job token outside a request on a route
// of the list. It asks the rule of job tokens for all else.
//
// Defense in depth: jobRouteGate refuses the request before its handler runs. This
// rule does not rely on it, so a job token that a handler reads in a way that the
// gate does not know still reaches no other route.
type jobRouteRule struct {
	identity.JobTokenRule
}

var _ identity.Authorizer = jobRouteRule{Next: nil, Units: nil, UnitIDs: nil}

// Authorize implements identity.Authorizer.
func (r jobRouteRule) Authorize(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object,
) error {
	if r.closed(ctx, p) {
		return routeDenied(p, action, obj)
	}

	return r.JobTokenRule.Authorize(ctx, p, action, obj)
}

// ListObjects implements identity.Authorizer. It lists nothing for a job token on
// another route.
func (r jobRouteRule) ListObjects(
	ctx context.Context, p identity.Principal, action identity.Action,
) (identity.Scope, error) {
	if r.closed(ctx, p) {
		var none identity.Scope

		return none, nil
	}

	return r.JobTokenRule.ListObjects(ctx, p, action)
}

// AuthorizeStartupRead decides the read of the entitlement set as the rule of job
// tokens does, on a route of the list only.
func (r jobRouteRule) AuthorizeStartupRead(
	ctx context.Context, p identity.Principal, ns namespace.Name,
) (string, error) {
	if r.closed(ctx, p) {
		return "", routeDenied(p, identity.ActionNamespaceRead, identity.NamespaceObject(ns))
	}

	return r.JobTokenRule.AuthorizeStartupRead(ctx, p, ns)
}

// JobOrganization decides the read of the organization of the job as the rule of
// job tokens does, on a route of the list only.
func (r jobRouteRule) JobOrganization(
	ctx context.Context, p identity.Principal,
) (namespace.Name, string, error) {
	if r.closed(ctx, p) {
		return "", "", routeDenied(p, identity.ActionCallerRead, identity.CallerObject())
	}

	return r.JobTokenRule.JobOrganization(ctx, p)
}

// closed reports whether p claims to be a job token on a route that is not on the
// list.
func (jobRouteRule) closed(ctx context.Context, p identity.Principal) bool {
	return p.ClaimsJob() && !onJobRoute(ctx)
}

// routeDenied returns the refusal of action on obj for a route off the list.
func routeDenied(p identity.Principal, action identity.Action, obj identity.Object) error {
	return errors.Join(errJobTokenRoute, &identity.DeniedError{Subject: p.Subject, Action: action, Object: obj})
}
