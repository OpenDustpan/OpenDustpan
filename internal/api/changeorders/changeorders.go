// Package changeorders serves the tool-neutral change order API: a person
// creates, lists, reads and closes a change order of many stacks and
// workspaces of one namespace. The API is an HTTP adapter with its own route
// table. It never imports another API adapter: tools share concepts through
// the core alone.
package changeorders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/changeordersvc"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/changeorder"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// ErrMissingDependency reports a Config without a required dependency.
var ErrMissingDependency = errors.New("missing dependency")

// Service is the change order service that the routes call. The
// changeordersvc.Service implements it, and checks each action again.
type Service interface {
	Create(ctx context.Context, p identity.Principal, ns namespace.Name, in changeordersvc.CreateInput) (
		changeorder.Order, error)
	Get(ctx context.Context, p identity.Principal, ns namespace.Name, id changeorder.ID) (changeorder.Order, error)
	List(ctx context.Context, p identity.Principal, q changeorder.Filter) (changeordersvc.ListResult, error)
	Close(ctx context.Context, p identity.Principal, ns namespace.Name, id changeorder.ID,
		in changeordersvc.CloseInput) (changeorder.Order, error)
	// PrincipalID returns the stable ID of the stored principal of p, or ""
	// for a caller with no stored principal.
	PrincipalID(ctx context.Context, p identity.Principal) string
}

// Orders reads one change order for the route wrapper, before any check.
// The change order store implements it.
type Orders interface {
	// GetChangeOrder returns the change order id, or changeorder.ErrNotFound.
	GetChangeOrder(ctx context.Context, id changeorder.ID) (changeorder.Order, error)
}

// Config holds the dependencies of a Handler. Sessions checks the console
// session cookie of a request with no Authorization header; nil accepts
// access tokens only. Idempotency serves the Idempotency-Key header of the
// create and the close; nil refuses a request with the header.
type Config struct {
	Namespaces *namespace.Service
	Units      changeordersvc.Units
	Orders     Orders
	Service    Service
	// Idempotency serves the Idempotency-Key header. Nil answers a request
	// with the header with an error.
	Idempotency   *idempotent.Middleware
	Authenticator identity.Authenticator
	Authorizer    identity.Authorizer
	// Audit keeps the entries of the requests that the Authorizer refuses.
	Audit audit.Store
	// OnAuditFailure, when set, runs once for each refusal whose entry could
	// not be written, so the server can count it.
	OnAuditFailure func()
	// DenialLimiter bounds the audit entries of refused requests. Nil means a
	// limiter of this handler only.
	DenialLimiter *denylimit.Limiter
	Sessions      *sessionauth.Checker
	Logger        *slog.Logger
	// AddressGate checks the client address against the IP allowlist of
	// the namespace in the path, with no policy, before the lookup. Nil
	// skips that check.
	AddressGate route.AddressChecker
}

// Handler serves the change order API under /api/dustpan/v1/.
type Handler struct {
	namespaces *namespace.Service
	units      changeordersvc.Units
	orders     Orders
	service    Service
	idem       *idempotent.Middleware
	authn      identity.Authenticator
	sessions   *sessionauth.Checker
	guard      *refusal.Recorder
	addresses  route.AddressChecker
	logger     *slog.Logger
	mux        *route.Mux
	routes     []Route
}

// NewHandler returns a Handler. Every Config field except Idempotency,
// OnAuditFailure, DenialLimiter, Sessions and AddressGate is required.
func NewHandler(cfg Config) (*Handler, error) {
	switch {
	case cfg.Audit == nil:
		return nil, fmt.Errorf("%w: audit store", ErrMissingDependency)
	case cfg.Namespaces == nil:
		return nil, fmt.Errorf("%w: namespace service", ErrMissingDependency)
	case cfg.Units == nil:
		return nil, fmt.Errorf("%w: units", ErrMissingDependency)
	case cfg.Orders == nil:
		return nil, fmt.Errorf("%w: change order reader", ErrMissingDependency)
	case cfg.Service == nil:
		return nil, fmt.Errorf("%w: change order service", ErrMissingDependency)
	case cfg.Authenticator == nil:
		return nil, fmt.Errorf("%w: authenticator", ErrMissingDependency)
	case cfg.Authorizer == nil:
		return nil, fmt.Errorf("%w: authorizer", ErrMissingDependency)
	case cfg.Logger == nil:
		return nil, fmt.Errorf("%w: logger", ErrMissingDependency)
	}

	recorder, err := NewRecorder(cfg.Authorizer, cfg.Audit, cfg.Namespaces, cfg.Logger, cfg.OnAuditFailure)
	if err != nil {
		return nil, err
	}

	h := &Handler{
		namespaces: cfg.Namespaces, units: cfg.Units, orders: cfg.Orders, service: cfg.Service,
		idem: cfg.Idempotency, authn: cfg.Authenticator, sessions: cfg.Sessions,
		guard: recorder.WithLimiter(cfg.DenialLimiter), addresses: cfg.AddressGate, logger: cfg.Logger,
		mux: route.NewMux(), routes: nil,
	}

	h.routes = h.buildRoutes()
	for i := range h.routes {
		h.mux.HandleFunc(h.routes[i].Method+" "+h.routes[i].Path, h.enforce(h.routes[i]))
	}

	return h, nil
}

// surface names this API in the denial entries.
const surface = "changeorders"

// NewRecorder returns the denial recorder of this API. The server gives the
// service a Denials over a recorder of its own from this function, so the
// entries of the handler and of the service have the same shape.
func NewRecorder(
	authz identity.Authorizer, store audit.Store, namespaces refusal.Namespaces, logger *slog.Logger, onFailure func(),
) (*refusal.Recorder, error) {
	recorder, err := refusal.New(authz, store, namespaces, logger, onFailure)
	if err != nil {
		return nil, fmt.Errorf("denial recorder: %w", err)
	}

	return recorder.WithSurface(surface), nil
}

// Denials writes the denial entries of the change order service through a
// refusal recorder. It implements changeordersvc.Denials.
type Denials struct {
	Recorder *refusal.Recorder
}

var _ changeordersvc.Denials = Denials{Recorder: nil}

// Deny implements changeordersvc.Denials. The service has no request, so the
// entry has the request ID of ctx and no address.
func (d Denials) Deny(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object, reason string,
) {
	d.Recorder.Record(ctx, nil, p, refusal.Denial{
		Action: action, Object: obj, Reason: reason, ReasonWithin: nil, Window: 0,
	})
}

// Undecided implements changeordersvc.Denials.
func (d Denials) Undecided(
	ctx context.Context, p identity.Principal, action identity.Action, obj identity.Object, err error,
) {
	d.Deny(ctx, p, action, obj, refusal.FailureReason(err))
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

// RegisteredPatterns returns a copy of every ServeMux pattern the handler
// serves, in registration order.
func (h *Handler) RegisteredPatterns() []string {
	return h.mux.Patterns()
}

// errBody reports a request body or a query that is not valid.
var errBody = errors.New("request is not valid")

// errKeyUnavailable reports a request with the Idempotency-Key header on a
// server with no idempotency store.
var errKeyUnavailable = errors.New(
	"the Idempotency-Key header is not available on this server: send the request without it",
)

// notFoundText is the one text of an unknown change order and of a change
// order that the caller cannot read.
const notFoundText = "change order not found"

// writeError answers err in the error shape of the tool-neutral APIs.
func (h *Handler) writeError(ctx context.Context, w http.ResponseWriter, err error) {
	problem.Writer{Logger: h.logger, KeepDenied: nil, Classify: classify}.Write(ctx, w, err)
}

// classify returns the answer to an error of the change order API, and false
// for an error that it does not know. Package problem answers a denial
// before this classifier runs.
func classify(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, changeorder.ErrNotFound):
		// A fixed text: the answer is the same for an unknown change order
		// and for one that the caller cannot read.
		return problem.New(http.StatusNotFound, errcode.ChangeOrderNotFound, notFoundText), true
	case errors.Is(err, errBody):
		return problem.Refused(err, http.StatusBadRequest, errcode.ChangeOrderInvalid), true
	case errors.Is(err, errKeyUnavailable):
		return problem.Refused(err, http.StatusBadRequest, errcode.RequestIdempotencyKeyUnavailable), true
	case errors.Is(err, changeorder.ErrReasonRequired):
		return problem.RefusedText("a close needs a reason: send the field reason",
			http.StatusBadRequest, errcode.ChangeOrderReasonRequired), true
	case errors.Is(err, changeorder.ErrInvalid):
		return problem.Refused(err, http.StatusBadRequest, errcode.ChangeOrderInvalid), true
	case errors.Is(err, namespace.ErrFenced):
		return problem.Refused(err, http.StatusConflict, errcode.NamespaceFenced), true
	default:
		return classifyState(err)
	}
}

// classifyState maps the refusals of the state, the author and the limits.
func classifyState(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, changeorder.ErrConflict):
		return problem.RefusedText("the change order changed since you read it: read it again and send its version",
			http.StatusConflict, errcode.ChangeOrderConflict), true
	case errors.Is(err, changeorder.ErrApplying):
		return problem.Refused(err, http.StatusConflict, errcode.ChangeOrderApplying), true
	case errors.Is(err, changeorder.ErrFinished):
		return problem.Refused(err, http.StatusConflict, errcode.ChangeOrderFinished), true
	case errors.Is(err, changeorder.ErrTransition):
		return problem.Refused(err, http.StatusConflict, errcode.ChangeOrderTransition), true
	case errors.Is(err, changeorder.ErrNotAuthor):
		return problem.RefusedText("only an author of the change order can close it",
			http.StatusForbidden, errcode.ChangeOrderNotAuthor), true
	case errors.Is(err, changeorder.ErrAgentDenied):
		return problem.RefusedText("an agent cannot create or close a change order: a person must do it",
			http.StatusForbidden, errcode.ChangeOrderAgentDenied), true
	case errors.Is(err, changeorder.ErrLimit):
		return problem.Refused(err, http.StatusUnprocessableEntity, errcode.ChangeOrderLimit), true
	}

	return problem.Pass()
}

func (h *Handler) writeJSON(ctx context.Context, w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.logger.WarnContext(ctx, "write response failed", slog.String("error", err.Error()))
	}
}
