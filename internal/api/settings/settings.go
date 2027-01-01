// Package settings serves the tool-neutral API of the settings of a unit: the
// code location, the executor, the runner pool, the write-back options and
// the custom steps that a job reads at its start. A person reads the settings
// with the effective value of each field and its origin, replaces them with
// the version that the person read, resets them, and links many units at once.
// A read-only route answers a suggestion for the code location. It never sets
// a field.
//
// It is an HTTP adapter with its own route table. It never imports another
// API adapter: tools share concepts through the core alone.
package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/profileattachsvc"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/internal/textbody"
	"opendustpan.org/opendustpan/internal/unitsettingssvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/collection"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
	"opendustpan.org/opendustpan/pkg/unitsettings"
)

// ErrMissingDependency reports a Config without a required dependency.
var ErrMissingDependency = errors.New("missing dependency")

const (
	tokenScheme = "token "
	// bearerScheme is the scheme of the TFE-compatible API and the
	// installation API. This API accepts it too, so one client can read
	// every API.
	bearerScheme = "Bearer "
	// channelHeader names the request header that says where a request came
	// from, for the audit entry.
	channelHeader = "Dustpan-Channel"
	// idempotencyHeader is the header of the key of an idempotent write.
	idempotencyHeader = "Idempotency-Key"
	// ifMatchHeader is the header that carries the version that a write
	// replaces.
	ifMatchHeader = "If-Match"
)

// MaxBulkUnits is the largest number of units in one bulk call.
const MaxBulkUnits = 100

// Config holds the dependencies of a Handler. Sessions checks the console
// session cookie of a request with no Authorization header; nil accepts access
// tokens only. Suggestions may be nil: the suggestion route then answers an
// empty list.
type Config struct {
	Namespaces *namespace.Service
	Units      coreinventory.Reader
	Service    *unitsettingssvc.Service
	// Collections finds the collection of a path. Nil makes the routes of the
	// collection defaults answer 404.
	Collections *collection.Service
	// Execution tells what a start of a unit would use as its execution
	// settings.
	Execution *unitsettingssvc.Execution
	// Suggestions gives the suggestions for the code location of a unit.
	Suggestions   unitsettingssvc.Suggester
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
	// gives every adapter the same limiter. Nil means a limiter of this
	// handler only.
	DenialLimiter *denylimit.Limiter
	Sessions      *sessionauth.Checker
	Logger        *slog.Logger
	// Idempotency serves the Idempotency-Key header of a single write. Nil
	// makes every request with the header answer 400.
	Idempotency *idempotent.Middleware
	// Records keeps the replay records of the items of a bulk call. Nil makes
	// a bulk call with the header answer 400.
	Records idempotency.Store
	// Coverage checks a change of the code location of a unit that a profile
	// covers. Nil is a server with no profiles: the handler then approves no
	// location, so no job of the unit can get a profile later.
	Coverage Coverage
}

// Coverage checks the actions on the profiles that cover a unit.
// *profileattachsvc.Service satisfies it.
type Coverage interface {
	// CoversUnit reports whether any profile covers unit.
	CoversUnit(ctx context.Context, unit identity.Object) (bool, error)

	// CheckLocation returns the IDs of the attachments that cover unit, or the
	// refusal of the first action that the caller lacks.
	CheckLocation(ctx context.Context, checks profileattachsvc.LocationChecks, unit identity.Object,
	) ([]string, error)
}

// Handler serves the unit settings API under /api/dustpan/v1/.
type Handler struct {
	namespaces  *namespace.Service
	units       coreinventory.Reader
	service     *unitsettingssvc.Service
	collections *collection.Service
	execution   *unitsettingssvc.Execution
	suggestions unitsettingssvc.Suggester
	authn       identity.Authenticator
	sessions    *sessionauth.Checker
	guard       *refusal.Recorder
	// addresses checks the client address before the lookup.
	addresses route.AddressChecker
	logger    *slog.Logger
	mux       *patternMux
	routes    []Route
	idem      *idempotent.Middleware
	records   idempotency.Store
	coverage  Coverage
}

// NewHandler returns a Handler. Every Config field except Sessions and
// Suggestions is required.
func NewHandler(cfg Config) (*Handler, error) {
	switch {
	case cfg.Audit == nil:
		return nil, fmt.Errorf("%w: audit store", ErrMissingDependency)
	case cfg.Namespaces == nil:
		return nil, fmt.Errorf("%w: namespace service", ErrMissingDependency)
	case cfg.Units == nil:
		return nil, fmt.Errorf("%w: inventory reader", ErrMissingDependency)
	case cfg.Service == nil:
		return nil, fmt.Errorf("%w: unit settings service", ErrMissingDependency)
	case cfg.Execution == nil:
		return nil, fmt.Errorf("%w: execution settings", ErrMissingDependency)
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
		namespaces:  cfg.Namespaces,
		units:       cfg.Units,
		service:     cfg.Service,
		collections: cfg.Collections,
		execution:   cfg.Execution,
		suggestions: cfg.Suggestions,
		authn:       cfg.Authenticator,
		sessions:    cfg.Sessions,
		guard:       recorder.WithLimiter(cfg.DenialLimiter).WithSurface("unit-settings"),
		addresses:   cfg.AddressGate,
		logger:      cfg.Logger,
		mux:         newPatternMux(),
		routes:      nil,
		idem:        cfg.Idempotency,
		records:     cfg.Records,
		coverage:    cfg.Coverage,
	}

	h.routes = h.buildRoutes()
	for i := range h.routes {
		rt := h.routes[i]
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
// Authorization header uses the console session cookie, and the caller is
// its session, nil for a token. A request with an Authorization header never
// uses the cookie.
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

// errNotFound is the one answer for an unknown namespace, unit or collection, and
// an object that the caller cannot read. The answer never tells that the
// object exists.
var errNotFound = errors.New("not found")

// errNoRecord reports a reset of a unit that has no settings record.
var errNoRecord = errors.New("the unit has no settings record")

// errBody reports a request body that is not valid.
var errBody = errors.New("request body is not valid")

// errPreconditionRequired reports a write with no If-Match header.
var errPreconditionRequired = errors.New("send the If-Match header with the version that you read")

// errIfMatchInvalid reports an If-Match header that is not one version.
var errIfMatchInvalid = errors.New(`If-Match must be one stored version in quotes, for example "1"`)

// errBulkSize reports a bulk call with no unit or with too many.
var errBulkSize = fmt.Errorf("a bulk call needs 1 to %d units", MaxBulkUnits)

// errKeyUnsupported reports a request with an Idempotency-Key header to a route
// that takes none, or to a server that keeps no replay records.
var errKeyUnsupported = errors.New("this route does not take the Idempotency-Key header: send the request without it")

// writeError answers err in the error shape of the tool-neutral APIs.
func (h *Handler) writeError(ctx context.Context, w http.ResponseWriter, err error) {
	h.writer().Write(ctx, w, err)
}

func (h *Handler) writer() problem.Writer {
	return problem.Writer{Logger: h.logger, KeepDenied: keepDenied, Classify: classify}
}

// keepDenied answers a refused change of the code location with its own text,
// which names the actions and, for a caller who may read it, the profile. It
// also adds the field that triggered the refusal and the step that helps to
// the answer to a caller who lacks the action on the Git host connections: a
// person who manages one unit can meet this refusal, and cannot see who holds
// the right to grant the action. Every other denial keeps the shared answer.
func keepDenied(err error) (problem.Problem, bool) {
	if denied, ok := errors.AsType[*profileattachsvc.LocationDeniedError](err); ok {
		return problem.New(http.StatusForbidden, errcode.AccessDenied, denied.Error()), true
	}

	var none problem.Problem

	denial, ok := errors.AsType[*identity.DeniedError](err)
	if !ok || denial == nil || denial.Action != identity.ActionNamespaceUseGitHostConnection {
		return none, false
	}

	p := problem.Writer{Logger: nil, KeepDenied: nil, Classify: nil}.Problem(err)
	// Another refusal can wrap the denial, for example the one of an access
	// limit. A grant does not help there, so its answer stays.
	if p.Code != errcode.AccessDenied {
		return p, true
	}

	if denied, ok := errors.AsType[*unitsettingssvc.DeniedError](err); ok && len(denied.Fields) > 0 {
		p.Message += " for " + fieldsText(denied.Fields)
	}

	p.Message += ": ask a person with the action " + string(identity.ActionNamespaceManageAccess) +
		" on the namespace, for example an administrator, to grant it to you"

	return p, true
}

// fieldsText names the fields that triggered a refusal. It uses only the names
// of fields that the server sets, never a value from the request.
func fieldsText(fields []string) string {
	if len(fields) == 1 {
		return "the field " + fields[0]
	}

	return "the fields " + strings.Join(fields, ", ")
}

// classify returns the answer to an error of the unit settings API, and false
// for an error that it does not know. Package problem answers a denial before
// this classifier runs, and the shared classes answer the rest.
func classify(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, namespace.ErrNotFound),
		errors.Is(err, unitsettings.ErrUnknownUnit), errors.Is(err, unitsettings.ErrUnknownCollection):
		return problem.New(http.StatusNotFound, errcode.UnitSettingsNotFound, errNotFound.Error()), true
	case errors.Is(err, errNoRecord), errors.Is(err, unitsettings.ErrNotFound):
		return problem.New(http.StatusNotFound, errcode.UnitSettingsNotFound, errNoRecord.Error()), true
	case errors.Is(err, errKeyUnsupported):
		return problem.New(http.StatusBadRequest, errcode.RequestIdempotencyKeyUnsupported,
			errKeyUnsupported.Error()), true
	case errors.Is(err, errPreconditionRequired):
		return problem.New(http.StatusPreconditionRequired, errcode.RequestPreconditionRequired,
			errPreconditionRequired.Error()), true
	case errors.Is(err, errIfMatchInvalid):
		return problem.New(http.StatusBadRequest, errcode.RequestIfMatchInvalid, errIfMatchInvalid.Error()), true
	case errors.Is(err, unitsettings.ErrConflict):
		return problem.New(
			http.StatusPreconditionFailed,
			errcode.RequestPreconditionFailed,
			"the settings, the default connection or the attached profiles changed since your read: read them again",
		), true
	case errors.Is(err, profile.ErrInvalid):
		return problem.New(http.StatusConflict, errcode.ProfileInvalid, "a profile attachment of this unit has "+
			"stored values that are not valid: remove it, then change the code location"), true
	case errors.Is(err, errBulkSize):
		return problem.New(http.StatusBadRequest, errcode.UnitSettingsBulkSize, errBulkSize.Error()), true
	}

	return classifyBody(err)
}

// classifyBody maps the errors of the body and the rules of the settings.
func classifyBody(err error) (problem.Problem, bool) {
	if tooLarge, ok := errors.AsType[*textbody.TooLargeError](err); ok {
		return problem.New(http.StatusRequestEntityTooLarge, errcode.RequestBodyTooLarge, tooLarge.Error(),
			errcode.Quantity("maxBytes", tooLarge.Limit)), true
	}

	if override, ok := errors.AsType[*unitsettings.OverrideError](err); ok {
		return problem.New(http.StatusConflict, errcode.UnitSettingsApplyTimingForbidden, override.Error(),
			errcode.Identifier("level", string(override.Level))), true
	}

	switch {
	case errors.Is(err, textbody.ErrRepeatedKey):
		return problem.New(http.StatusBadRequest, errcode.RequestBodyInvalid,
			"the body names a key two times: send each key one time"), true
	case errors.Is(err, errBody), errors.Is(err, textbody.ErrEmpty), errors.Is(err, textbody.ErrText),
		errors.Is(err, textbody.ErrJSON), errors.Is(err, textbody.ErrUnreadable):
		return problem.New(http.StatusBadRequest, errcode.RequestBodyInvalid,
			"send one JSON object with a known field set"), true
	case errors.Is(err, unitsettings.ErrInvalid):
		return problem.Refused(err, http.StatusBadRequest, errcode.UnitSettingsInvalid), true
	case errors.Is(err, unitsettingssvc.ErrPreMergeUnavailable):
		return problem.New(http.StatusUnprocessableEntity, errcode.UnitSettingsApplyTimingUnavailable,
			"this server cannot apply before the merge yet: set the apply timing to post-merge"), true
	case errors.Is(err, unitsettingssvc.ErrConnectionUnknown):
		return problem.New(http.StatusUnprocessableEntity, errcode.UnitSettingsConnectionUnknown,
			"the namespace has no Git host connection with this ID"), true
	case errors.Is(err, unitsettingssvc.ErrConnectionLacksCapability):
		return problem.Refused(err, http.StatusUnprocessableEntity, errcode.UnitSettingsConnectionLacksCapability), true
	case errors.Is(err, unitsettingssvc.ErrProfileUnknown):
		return problem.New(http.StatusUnprocessableEntity, errcode.UnitSettingsProfileUnknown,
			"the namespace has no profile with this ID"), true
	case errors.Is(err, unitsettingssvc.ErrPoolUnknown):
		return problem.New(http.StatusUnprocessableEntity, errcode.UnitSettingsPoolUnknown,
			"the namespace has no runner pool for jobs with this ID"), true
	}

	return problem.Pass()
}

func (h *Handler) writeJSON(ctx context.Context, w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)

	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.logger.WarnContext(ctx, "write response failed", slog.String("error", err.Error()))
	}
}
