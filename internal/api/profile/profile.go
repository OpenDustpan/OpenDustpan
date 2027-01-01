// Package profile serves the tool-neutral REST API of profiles under
// /api/dustpan/v1/namespaces/{namespace}/profiles. It is an HTTP adapter with
// its own route table. It never imports another API adapter: tools share
// concepts through the core alone.
package profile

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/api/faultlog"
	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/profileattachsvc"
	"opendustpan.org/opendustpan/internal/profilediff"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/profile"
)

// ErrMissingDependency reports a Config without a required dependency.
var ErrMissingDependency = errors.New("missing dependency")

const (
	// v1Prefix is the prefix of the tool-neutral REST API.
	v1Prefix = "/api/dustpan/v1"
	// channelHeader says where a request came from, for the audit entry.
	channelHeader = "Dustpan-Channel"
)

// Config holds the dependencies of a Handler. Every field except Now and
// Sessions is required.
type Config struct {
	Profiles *profile.Service
	// Diffs compares revisions on the profile service. It is required.
	Diffs DiffService
	// Attachments attaches profiles to objects. It is required.
	Attachments *profileattachsvc.Service
	// Opens serves the open and the session read. Nil means Profiles. A test
	// sets it to count the calls that reach the service.
	Opens         OpenService
	Authenticator identity.Authenticator
	Authorizer    identity.Authorizer
	// AddressGate checks the client address against the IP allowlist of
	// the namespace in the path, with no policy, before the lookup. Nil
	// skips that check.
	AddressGate route.AddressChecker
	// Audit keeps the entries of the requests that the Authorizer refuses. Nil
	// writes none.
	Audit audit.Store
	// Namespaces reads the namespace of an entry that the shared denial limiter
	// flushes for a key of another adapter. Nil makes such a flush entry fail
	// with a count in OnAuditFailure.
	Namespaces refusal.Namespaces
	// OnAuditFailure, when set, runs once for each refusal whose entry could not
	// be written, so the server can count it.
	OnAuditFailure func()
	// DenialLimiter bounds the audit entries of refused requests. The server
	// gives every adapter the same limiter, so its bound on keys holds for all
	// of them. Nil means a limiter of this handler only.
	DenialLimiter *denylimit.Limiter
	// Sessions checks the console session cookie of a request with no
	// Authorization header. Nil accepts access tokens only.
	Sessions *sessionauth.Checker
	// SessionPolicy gives the fresh-authentication window of the session policy.
	// Nil means session.DefaultFreshAuth.
	SessionPolicy SessionPolicy
	// Idempotency serves the Idempotency-Key header. Nil makes every request
	// with the header answer 400.
	Idempotency *idempotent.Middleware
	Logger      *slog.Logger
	Now         func() time.Time
}

// OpenService is the part of the profile service that the open routes call.
type OpenService interface {
	Open(ctx context.Context, a *profile.Actor, in profile.OpenInput) (profile.Opened, error)
	ReadSession(
		ctx context.Context, a *profile.Actor, ns namespace.Name, id string, paths []string,
	) (profile.SessionData, error)
	EndDeniedSession(ctx context.Context, a *profile.Actor, ns namespace.Name, id string) error
}

// DiffService compares two revisions. *profilediff.Service implements it.
type DiffService interface {
	Diff(ctx context.Context, a *profile.Actor, req profilediff.Request) (profilediff.Result, error)
}

// Handler serves the profile API.
type Handler struct {
	addresses route.AddressChecker
	profiles  *profile.Service
	diffs     DiffService
	// attachments attaches profiles to objects.
	attachments *profileattachsvc.Service
	opens       OpenService
	authn       identity.Authenticator
	authz       identity.Authorizer
	guard       *refusal.Recorder
	sessions    *sessionauth.Checker
	policy      SessionPolicy
	idem        *idempotent.Middleware
	logger      *slog.Logger
	// freshGuard asks for a fresh authentication when the policy requires
	// one. NewHandler sets a guard that always requires the step (fail
	// closed); SetFreshPolicy replaces it.
	freshGuard freshstep.Guard
	mux        *route.Mux
	routes     []Route
}

// NewHandler returns a Handler.
func NewHandler(cfg Config) (*Handler, error) {
	switch {
	case cfg.Audit == nil:
		return nil, fmt.Errorf("%w: audit store", ErrMissingDependency)
	case cfg.Profiles == nil:
		return nil, fmt.Errorf("%w: profile service", ErrMissingDependency)
	case cfg.Diffs == nil:
		return nil, fmt.Errorf("%w: diff service", ErrMissingDependency)
	case cfg.Attachments == nil:
		return nil, fmt.Errorf("%w: profile attachment service", ErrMissingDependency)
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

	var opens OpenService = cfg.Profiles
	if cfg.Opens != nil {
		opens = cfg.Opens
	}

	h := &Handler{
		profiles:    cfg.Profiles,
		diffs:       cfg.Diffs,
		attachments: cfg.Attachments,
		opens:       opens,
		authn:       cfg.Authenticator,
		authz:       cfg.Authorizer,
		guard:       recorder.WithLimiter(cfg.DenialLimiter).WithSurface("profile"),
		addresses:   cfg.AddressGate,
		sessions:    cfg.Sessions,
		policy:      cfg.SessionPolicy,
		idem:        cfg.Idempotency,
		logger:      cfg.Logger,
		freshGuard:  freshstep.Guard{},
		mux:         route.NewMux(),
		routes:      nil,
	}

	// A handler with no SetFreshPolicy call requires the fresh step.
	h.SetFreshPolicy(nil)

	h.routes = h.buildRoutes()
	for i := range h.routes {
		rt := &h.routes[i]
		h.mux.HandleFunc(rt.Method+" "+rt.Path, h.enforce(*rt))
	}

	return h, nil
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

// writeError answers err through the shared error module of the
// tool-neutral APIs, with the classes of the profile service.
func (h *Handler) writeError(ctx context.Context, w http.ResponseWriter, err error) {
	// A missing profile is checked on its namespace. Give the same answer
	// for a denied profile without changing the audit target or other APIs.
	if denial, ok := errors.AsType[*identity.DeniedError](err); ok && denial != nil && denial.Object.IsProfile() {
		public := *denial
		public.Object = identity.NamespaceObject(denial.Object.Namespace())
		err = errors.Join(&public, err)
	}

	if errors.Is(err, profileattachsvc.ErrNoPrincipal) && err.Error() != profileattachsvc.ErrNoPrincipal.Error() {
		// The answer is the refusal, so this line is the only trace of the entry.
		faultlog.LogFault(ctx, h.logger, "audit append of a refused attachment failed", faultlog.Cause(err),
			"audit.append")
	}

	problem.Writer{Logger: h.logger, KeepDenied: keepDenied, Classify: profileErrors}.Write(ctx, w, err)
}

// profileErrorRow maps one sentinel of the profile service to its answer.
type profileErrorRow struct {
	sentinel error
	status   int
	code     string
}

// profileErrorTable returns the answers of the profile service, with the open
// rows first. A table keeps the mapping free of one branch per sentinel, and a
// function keeps the fixed table out of package state.
func profileErrorTable() []profileErrorRow {
	return []profileErrorRow{
		{sentinel: profile.ErrProvider, status: http.StatusUnprocessableEntity, code: errcode.ProfileProvider},
		{sentinel: profile.ErrNeverStore, status: http.StatusUnprocessableEntity, code: errcode.ProfileNeverStore},
		{sentinel: profile.ErrFinal, status: http.StatusUnprocessableEntity, code: errcode.ProfileFinal},
		{sentinel: profile.ErrReference, status: http.StatusUnprocessableEntity, code: errcode.ProfileReference},
		{sentinel: profile.ErrUnfinished, status: http.StatusServiceUnavailable, code: errcode.ProfileUnfinished},
		{sentinel: profile.ErrImportCycle, status: http.StatusUnprocessableEntity, code: errcode.ProfileImportCycle},
		{sentinel: profile.ErrInUse, status: http.StatusConflict, code: errcode.ProfileInUse},
		{
			sentinel: profile.ErrDeletionProtected,
			status:   http.StatusConflict,
			code:     errcode.ProfileDeletionProtected,
		},
		{sentinel: profile.ErrUnknownObject, status: http.StatusNotFound, code: errcode.ProfileObjectNotFound},
		{sentinel: profile.ErrNotFound, status: http.StatusNotFound, code: errcode.ProfileNotFound},
		{
			sentinel: profile.ErrSchemaVersion,
			status:   http.StatusUnprocessableEntity,
			code:     errcode.ProfileSchemaVersion,
		},
		{sentinel: profile.ErrLimit, status: http.StatusUnprocessableEntity, code: errcode.ProfileLimit},
		{sentinel: profile.ErrInvalid, status: http.StatusBadRequest, code: errcode.ProfileInvalid},
		{sentinel: profile.ErrConflict, status: http.StatusConflict, code: errcode.ProfileConflict},
	}
}

// profileErrors maps the errors of the profile service and of the fresh
// sign-in that a profile change needs.
func profileErrors(err error) (problem.Problem, bool) {
	if p, ok := freshErrors(err); ok {
		return p, true
	}

	for _, row := range profileErrorTable() {
		if errors.Is(err, row.sentinel) {
			return problem.New(row.status, row.code, err.Error()), true
		}
	}

	return problem.Pass()
}

// keepDenied answers the classes of the profile API that wrap a denial and have
// their own answer: a refused change of a flag, a refused change of the routing
// of a profile, the refused reads of a rollback, a source that the caller cannot
// read, and an attachment authority that cannot open the profile.
// The text is the text of the refusal alone. The answer for a source has its
// place in the document and never the name of the stack or workspace, which can be
// another one now.
//
// Defense in depth: the service joins no fault to a refusal. This function does
// not rely on that, so a wrap of a refusal never reaches the caller.
func keepDenied(err error) (problem.Problem, bool) {
	// First, so that an error with a second refusal keeps the action that the caller
	// needs on the source. The text of the error can name the source, so the answer
	// never uses it.
	if source, ok := errors.AsType[*profile.SourceError](err); ok {
		if source.Path == "" {
			return problem.Denied(err, source.Error())
		}

		return problem.Denied(err, source.Path+": you need the action "+string(identity.ActionUnitReadOutputs)+
			" on this stack or workspace")
	}

	// A denial with a code of its own, and a denial of a job token, keep their answer.
	if hidden, ok := errors.AsType[*profile.HiddenReadsError](err); ok &&
		errcode.Forbidden(err) == errcode.AccessDenied && identity.JobTokenRefusalText(err) == "" {
		return problem.New(http.StatusForbidden, errcode.AccessDenied, hidden.Error()), true
	}

	if flags, ok := errors.AsType[*profile.FlagError](err); ok {
		return problem.New(http.StatusForbidden, errcode.ProfileFlagChangeNeedsManage, flags.Error()), true
	}

	// The error can also hold the failure to record the refusal, with text of the
	// database. The answer holds only the fixed text of the class.
	for _, class := range []error{profileattachsvc.ErrNoPrincipal, profile.ErrAttachmentAuthority} {
		if errors.Is(err, class) {
			return problem.New(http.StatusForbidden, errcode.ProfileAttachmentAuthority, class.Error()), true
		}
	}

	if routing, ok := errors.AsType[*profile.RoutingError](err); ok {
		return problem.New(http.StatusForbidden, errcode.ProfileRoutingChangeNeedsOpen, routing.Error()), true
	}

	return problem.Pass()
}

// freshErrors maps the errors of the fresh sign-in check: a request with no
// console session, or a reveal with no fresh authentication check, fails
// closed.
func freshErrors(err error) (problem.Problem, bool) {
	if p, ok := problem.FactorStep(err); ok {
		return p, true
	}

	switch {
	case errors.Is(err, errFreshStepRequired), errors.Is(err, profile.ErrFreshRequired):
		return problem.New(
			http.StatusForbidden,
			errcode.MFAFreshStepRequired,
			sessionauth.FreshStepRequiredMessage,
		), true
	case errors.Is(err, errReauthenticate):
		p := problem.New(http.StatusUnauthorized, errcode.MFAFreshStepRequired, err.Error())

		if old, ok := errors.AsType[reauthenticateError](err); ok {
			p.Reauthenticate = old.path
		}

		return p, true
	default:
		return problem.Pass()
	}
}

func (h *Handler) writeJSON(ctx context.Context, w http.ResponseWriter, status int, body any) {
	problem.WriteJSON(ctx, h.logger, w, status, body)
}
