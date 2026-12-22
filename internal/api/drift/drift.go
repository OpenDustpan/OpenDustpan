// Package drift serves the tool-neutral drift API: a person starts a drift
// check of a unit and reads the latest drift result of the unit. The API is an
// HTTP adapter with its own route table. It never imports another API
// adapter: tools share concepts through the core alone.
package drift

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/internal/api/admit"
	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/api/startrefusal"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/drift"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// ErrMissingDependency reports a Config without a required dependency.
var ErrMissingDependency = errors.New("missing dependency")

const (
	tokenScheme = "token "
	// bearerScheme is the scheme of the TFE-compatible API and the
	// installation API. This API accepts it too, so one client can read
	// every API.
	bearerScheme = "Bearer "
)

// Config holds the dependencies of a Handler. Sessions checks the console
// session cookie of a request with no Authorization header; nil accepts
// access tokens only.
type Config struct {
	Namespaces *namespace.Service
	// Units finds a live unit by its unit ID.
	Units coreinventory.Reader
	// Results reads the latest drift result of a unit.
	Results drift.Store
	// Checker starts the drift checks. Nil serves the read route only: a
	// server that lacks a port of the job service starts no job.
	Checker drift.Checker
	// Workers tells the start of a durable operation whether a worker runs.
	// Nil admits every start.
	Workers       admit.Source
	Authenticator identity.Authenticator
	Authorizer    identity.Authorizer
	// AddressGate checks the client address against the IP allowlist of
	// the namespace in the path, with no policy, before the lookup. Nil
	// skips that check.
	AddressGate route.AddressChecker
	// Audit keeps the entries of the requests that the Authorizer refuses.
	// Required: a handler that cannot write the entry of a refusal does not
	// start.
	Audit audit.Store
	// OnAuditFailure, when set, runs once for each refusal whose entry could not
	// be written, so the server can count it.
	OnAuditFailure func()
	// DenialLimiter bounds the audit entries of refused requests. The server
	// gives every adapter the same limiter, so its bound on keys holds for all
	// of them. Nil means a limiter of this handler only.
	DenialLimiter *denylimit.Limiter
	Sessions      *sessionauth.Checker
	Logger        *slog.Logger
}

// Handler serves the drift API under /api/dustpan/v1/.
type Handler struct {
	addresses  route.AddressChecker
	namespaces *namespace.Service
	units      coreinventory.Reader
	results    drift.Store
	checker    drift.Checker
	workers    admit.Source
	authn      identity.Authenticator
	sessions   *sessionauth.Checker
	guard      *refusal.Recorder
	logger     *slog.Logger
	mux        *patternMux
	routes     []Route
}

// NewHandler returns a Handler. Every Config field except Checker and
// Sessions is required.
func NewHandler(cfg Config) (*Handler, error) {
	switch {
	case cfg.Audit == nil:
		return nil, fmt.Errorf("%w: audit store", ErrMissingDependency)
	case cfg.Namespaces == nil:
		return nil, fmt.Errorf("%w: namespace service", ErrMissingDependency)
	case cfg.Units == nil:
		return nil, fmt.Errorf("%w: inventory reader", ErrMissingDependency)
	case cfg.Results == nil:
		return nil, fmt.Errorf("%w: drift store", ErrMissingDependency)
	case cfg.Authenticator == nil:
		return nil, fmt.Errorf("%w: authenticator", ErrMissingDependency)
	case cfg.Authorizer == nil:
		return nil, fmt.Errorf("%w: authorizer", ErrMissingDependency)
	case cfg.Logger == nil:
		return nil, fmt.Errorf("%w: logger", ErrMissingDependency)
	}

	recorder, err := refusal.New(cfg.Authorizer, cfg.Audit, cfg.Namespaces, cfg.Logger, cfg.OnAuditFailure)
	if err != nil {
		return nil, fmt.Errorf("denial recorder: %w", err)
	}

	h := &Handler{
		namespaces: cfg.Namespaces,
		units:      cfg.Units,
		results:    cfg.Results,
		checker:    cfg.Checker,
		workers:    cfg.Workers,
		authn:      cfg.Authenticator,
		sessions:   cfg.Sessions,
		guard:      recorder.WithLimiter(cfg.DenialLimiter).WithSurface("drift"),
		addresses:  cfg.AddressGate,
		logger:     cfg.Logger,
		mux:        newPatternMux(),
		routes:     nil,
	}

	h.routes = h.buildRoutes()
	for _, rt := range h.routes {
		h.mux.HandleFunc(rt.Method+" "+rt.Path, h.enforce(rt))
	}

	return h, nil
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

// authenticate resolves the "Authorization: token <t>" or the
// "Authorization: Bearer <t>" header to a principal. A request with no
// Authorization header uses the console session cookie, and the bool
// reports that the cookie signed it in. A request with an Authorization
// header never uses the cookie.
func (h *Handler) authenticate(r *http.Request) (identity.Principal, bool, error) {
	header := apidesc.Header(r, "Authorization")
	if header == "" {
		p, _, err := h.sessions.Authenticate(r)

		return p, err == nil, err
	}

	raw, ok := strings.CutPrefix(header, tokenScheme)
	if !ok {
		raw, ok = strings.CutPrefix(header, bearerScheme)
	}

	if !ok || raw == "" {
		return identity.Principal{}, false, identity.ErrUnauthenticated
	}

	p, err := h.authn.AuthenticateToken(r.Context(), raw)

	return p, false, err
}

// errNotFound is the one answer for an unknown namespace, an unknown unit, a
// unit of another namespace, a purged unit, and a unit that the caller cannot
// read. The answer never tells that the unit exists.
var errNotFound = errors.New("not found")

// errBody reports a request body that is not valid.
var errBody = errors.New("request body is not valid")

// writeError answers err in the error shape of the tool-neutral APIs. The
// classifier of this API answers the errors of a drift check, and package
// problem answers the rest.
func (h *Handler) writeError(ctx context.Context, w http.ResponseWriter, err error) {
	problem.Writer{Logger: h.logger, KeepDenied: startrefusal.KeepDenied, Classify: classify}.Write(ctx, w, err)
}

// classify returns the answer to an error of the drift API, and false for an
// error that it does not know. Package problem answers a denial before this
// classifier runs, and the refusals of the credential, the namespace and the
// maintenance mode in the same words for every API.
func classify(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, namespace.ErrNotFound), errors.Is(err, job.ErrNotFound):
		return problem.New(http.StatusNotFound, errcode.UnitNotFound, errNotFound.Error()), true
	case errors.Is(err, errBody):
		return problem.Refused(err, http.StatusBadRequest, errcode.RequestBodyInvalid), true
	case errors.Is(err, namespace.ErrFenced):
		return problem.Refused(err, http.StatusConflict, errcode.NamespaceFenced), true
	default:
		if answer, ok := startrefusal.Classify(err); ok {
			return answer, true
		}

		return classifyStart(err)
	}
}

// classifyStart maps the refusals of a request to start a drift check.
func classifyStart(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, job.ErrKeyConflict):
		// Two starts of one unit in one minute share a key. A second start with
		// another pool, location or reason is another request with that key.
		return problem.Refused(err, http.StatusConflict, errcode.DriftStartConflict), true
	case errors.Is(err, job.ErrUnitOutsideFence):
		// The text of this refusal can hold the text of a driver error. Send a
		// fixed text. Defense in depth: this case does not rely on the store to
		// keep driver text, a namespace name or a unit ID out of its error.
		return problem.RefusedText("the unit is not a live unit of this namespace",
			http.StatusBadRequest, errcode.JobInvalid), true
	case errors.Is(err, job.ErrInvalid), errors.Is(err, drift.ErrInvalid):
		return problem.Refused(err, http.StatusBadRequest, errcode.JobInvalid), true
	case errors.Is(err, runner.ErrPoolRequired):
		return problem.New(http.StatusConflict, errcode.RunnerPoolRequired, problem.JobPoolRequired,
			errcode.Identifier("purpose", "jobs"), errcode.Identifier("feature", "drift-check")), true
	case errors.Is(err, job.ErrUnsupported):
		return problem.RefusedText(problem.Detail(err, job.ErrUnsupported),
			http.StatusUnprocessableEntity, errcode.JobUnsupported), true
	case errors.Is(err, job.ErrPolicyDenied):
		return problem.Refused(err, http.StatusForbidden, errcode.JobPolicyDenied), true
	case errors.Is(err, job.ErrGateEnforced):
		return problem.Refused(err, http.StatusForbidden, errcode.JobGateEnforced), true
	case errors.Is(err, job.ErrAgentDenied):
		return problem.Refused(err, http.StatusForbidden, errcode.JobAgentDenied), true
	case errors.Is(err, job.ErrFrozen):
		return problem.Refused(err, http.StatusConflict, errcode.JobFrozen), true
	case errors.Is(err, job.ErrLimit):
		return problem.Refused(err, http.StatusTooManyRequests, errcode.JobLimit), true
	}

	// Not a refusal of a start: package problem answers the error.
	return problem.Pass()
}

func (h *Handler) writeJSON(ctx context.Context, w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.logger.WarnContext(ctx, "write response failed", slog.String("error", err.Error()))
	}
}
