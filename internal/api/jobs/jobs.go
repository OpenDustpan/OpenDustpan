// Package jobs serves the tool-neutral jobs API: a person reads a job, its
// phases and their records. The API is an HTTP adapter with its own route
// table. It never imports another API adapter: tools share concepts through
// the core alone.
package jobs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/admit"
	"opendustpan.org/opendustpan/internal/api/apidesc"
	"opendustpan.org/opendustpan/internal/api/idempotent"
	"opendustpan.org/opendustpan/internal/api/problem"
	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/api/route"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/freshstep"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/identity"
	coreinventory "opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/workspace"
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
	Jobs       job.Store
	// Units finds a live unit by its stable ID. The list reads it to check
	// whether the caller may list the unit of a damaged row. Nil counts no
	// damaged row: a row whose unit cannot be resolved is never counted.
	Units coreinventory.Reader
	// Artifacts opens the logs of jobs. Nil serves no log route: a server
	// that lacks a port of the artifact reader has no log to read.
	Artifacts job.ArtifactReader
	// PlanReaders make the masked summary of a stored plan, one reader for
	// each tool. Without one, or without Artifacts, the handler serves no plan
	// route.
	PlanReaders []plansummary.PlanReader
	// PlanRevealers make the summary with the plain values, one revealer for
	// each tool. Without one, the handler serves no reveal of a plan.
	PlanRevealers []plansummary.PlanRevealer
	// Starter starts jobs. Nil serves the read route only: a server that lacks
	// a port of the job service starts no job.
	Starter job.Starter
	// Edits shows the values of the edits of a write-back job. Nil serves no
	// route for them: the server then starts no write-back job.
	Edits EditViewer
	// Decisions reads the decision records of the plans of jobs, for the names of
	// the gates in the read of one job. Nil names none: a server that keeps no
	// gates has no record.
	Decisions DecisionRecords
	// Idempotency keeps the answers of the routes that take the Idempotency-Key
	// header, except the start of a job, whose store keeps the key. Nil refuses a
	// key on such a route.
	Idempotency *idempotent.Middleware
	// Principals checks the stable ID of the requester on each confirmation verdict.
	Principals job.PrincipalIDs
	// Freezes creates, ends and lists the change freezes of a namespace. Nil
	// serves no freeze route.
	Freezes job.FreezeStore
	// Workers tells the start of a durable operation whether a worker runs.
	// Nil admits every start.
	Workers admit.Source
	// Pools names the runner pool of a job in the answer. Nil answers the pool
	// ID only: a server without runner stores has no pool to name.
	Pools runner.PoolReader
	// Runners lists the runners of the pool of a job. The read of a queued
	// job with required labels uses it to list the labels that no runner of
	// the pool reports. Nil answers no missing labels: a server without
	// runner stores has no runner to list.
	Runners       runner.MemberLister
	Authenticator identity.Authenticator
	Authorizer    identity.Authorizer
	// AddressGate checks the client address against the IP allowlist of
	// the namespace in the path, with no policy, before the lookup. Nil
	// skips that check.
	AddressGate route.AddressChecker
	// Audit keeps the entries of the requests that the Authorizer refuses. Nil
	// writes none.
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
	// Logs sets the limits of the log streams. Nil takes every default.
	Logs *LogOptions
	// Cursors seals the cursor of a page token, so a token names no job. With
	// no sealer, the job list reads every job to the end of the list, and the
	// token holds the ID of a job that the caller can read.
	Cursors secret.Wrapper
	// Approvers decides which subjects fill a slot of an approval gate, as the
	// job service does, so that the filled slots in the answer are the ones that
	// the matching counts. The zero value is the policy of a dev installation.
	Approvers gate.ApproverPolicy
	// Now is the clock of the freeze routes. It must be the clock of the job
	// service, so that a freeze starts at the time that the start check reads.
	// Nil takes the system clock.
	Now func() time.Time
	// FreshPolicy says if the approval of a destroy and the reveal of a plan
	// need a fresh authentication. Nil requires the step (fail closed).
	FreshPolicy freshstep.Policy
	// Unstored reads the recovery files of changing steps. Nil serves no
	// recovery file route and names none in a job document.
	Unstored UnstoredService
	// UnstoredInstaller installs a kept recovery file as the next state
	// version. Nil serves no store route.
	UnstoredInstaller UnstoredInstaller
	// LastDurable names the last durable state version of a unit in the job
	// document. Nil leaves it empty.
	LastDurable LastDurableReader
	// StateGuard checks the state.write gate of a manual recovery write. Nil
	// refuses the store route closed.
	StateGuard stategate.Guard
}

// Handler serves the jobs API under /api/dustpan/v1/.
type Handler struct {
	addresses  route.AddressChecker
	namespaces *namespace.Service
	jobs       job.Store
	units      coreinventory.Reader
	artifacts  job.ArtifactReader
	// planReaders holds the reader of each tool.
	planReaders map[string]plansummary.PlanReader
	// planRevealers holds the revealer of each tool. Only the reveal route
	// uses it.
	planRevealers map[string]plansummary.PlanRevealer
	// audit keeps the entry of each reveal of a plan, and onAuditFailure counts
	// an entry that the store did not keep.
	audit          audit.Store
	onAuditFailure func()
	// planReads limits the plan reads that run at one time.
	planReads *streamLimiter
	// planAnswers limits the plan requests that are open at one time.
	planAnswers *streamLimiter
	authz       identity.Authorizer
	logs        LogOptions
	streams     *streamLimiter
	cursors     secret.Wrapper
	approvers   gate.ApproverPolicy
	starter     job.Starter
	edits       EditViewer
	decisions   DecisionRecords
	idem        *idempotent.Middleware
	principals  job.PrincipalIDs
	freezes     job.FreezeStore
	workers     admit.Source
	pools       runner.PoolReader
	runners     runner.MemberLister
	authn       identity.Authenticator
	sessions    *sessionauth.Checker
	guard       *refusal.Recorder
	logger      *slog.Logger
	// freshGuard says if the approval of a destroy needs a fresh
	// authentication. A nil Config.FreshPolicy gives a guard that always
	// requires the step (fail closed).
	freshGuard  freshstep.Guard
	mux         *patternMux
	routes      []Route
	clock       func() time.Time
	unstored    UnstoredService
	installer   UnstoredInstaller
	lastDurable LastDurableReader
	stateAdmit  *stategate.Admitter
}

// NewHandler returns a Handler. Every Config field except Sessions is
// required.
func NewHandler(cfg Config) (*Handler, error) {
	if err := validateHandlerConfig(cfg); err != nil {
		return nil, err
	}

	recorder, err := refusal.New(cfg.Authorizer, cfg.Audit, cfg.Namespaces, cfg.Logger, cfg.OnAuditFailure)
	if err != nil {
		return nil, fmt.Errorf("denial recorder: %w", err)
	}
	admitted, err := newStateAdmit(cfg)
	if err != nil {
		return nil, err
	}

	h := &Handler{
		unstored:      cfg.Unstored,
		installer:     cfg.UnstoredInstaller,
		lastDurable:   cfg.LastDurable,
		stateAdmit:    admitted.admitter,
		namespaces:    cfg.Namespaces,
		jobs:          cfg.Jobs,
		units:         cfg.Units,
		artifacts:     cfg.Artifacts,
		planReaders:   map[string]plansummary.PlanReader{},
		planRevealers: map[string]plansummary.PlanRevealer{},
		audit:         cfg.Audit, onAuditFailure: cfg.OnAuditFailure,
		planReads:   newStreamLimiter(planReadsPerPrincipal, planReadsTotal),
		planAnswers: newStreamLimiter(planAnswersPerPrincipal, planAnswersTotal),
		authz:       cfg.Authorizer,
		logs:        logLimits(cfg.Logs),
		streams:     nil, cursors: cfg.Cursors,
		approvers: cfg.Approvers,
		edits:     cfg.Edits, starter: cfg.Starter, principals: cfg.Principals, decisions: cfg.Decisions,
		idem: cfg.Idempotency, freezes: cfg.Freezes,
		workers:    cfg.Workers,
		pools:      cfg.Pools,
		runners:    cfg.Runners,
		authn:      cfg.Authenticator,
		sessions:   cfg.Sessions,
		guard:      recorder.WithLimiter(cfg.DenialLimiter).WithSurface("jobs"),
		addresses:  cfg.AddressGate,
		logger:     cfg.Logger,
		freshGuard: newDestroyFreshGuard(cfg.FreshPolicy),
		mux:        newPatternMux(),
		routes:     nil,
		clock:      cfg.Now,
	}

	if h.clock == nil {
		h.clock = time.Now
	}

	for _, reader := range cfg.PlanReaders {
		h.planReaders[reader.Tool()] = reader
	}

	for _, revealer := range cfg.PlanRevealers {
		h.planRevealers[revealer.Tool()] = revealer
	}

	h.streams = newStreamLimiter(h.logs.PerPrincipal, h.logs.Total)
	h.routes = h.buildRoutes()
	for i := range h.routes {
		rt := &h.routes[i]
		h.mux.HandleFunc(rt.Method+" "+rt.Path, h.enforce(*rt))
	}

	return h, nil
}

func validateHandlerConfig(cfg Config) error {
	switch {
	case cfg.Audit == nil:
		return fmt.Errorf("%w: audit store", ErrMissingDependency)
	case cfg.Namespaces == nil:
		return fmt.Errorf("%w: namespace service", ErrMissingDependency)
	case cfg.Jobs == nil:
		return fmt.Errorf("%w: job store", ErrMissingDependency)
	case cfg.Authenticator == nil:
		return fmt.Errorf("%w: authenticator", ErrMissingDependency)
	case cfg.Authorizer == nil:
		return fmt.Errorf("%w: authorizer", ErrMissingDependency)
	case cfg.Logger == nil:
		return fmt.Errorf("%w: logger", ErrMissingDependency)
	default:
		return nil
	}
}

type stateAdmitDeps struct {
	admitter *stategate.Admitter
}

func newStateAdmit(cfg Config) (stateAdmitDeps, error) {
	if cfg.StateGuard == nil {
		return stateAdmitDeps{admitter: nil}, nil
	}
	admitter, err := stategate.New(cfg.StateGuard, cfg.Logger)
	if err != nil {
		return stateAdmitDeps{}, fmt.Errorf("state guard: %w", err)
	}

	return stateAdmitDeps{admitter: admitter}, nil
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

// authenticate resolves the "Authorization: token <t>" or the
// "Authorization: Bearer <t>" header to a principal. A request with no
// Authorization header uses the console session cookie, and returns the
// authenticated caller. A request with an Authorization
// header never uses the cookie.
func (h *Handler) authenticate(r *http.Request, path string) (identity.Principal, *sessionauth.Caller, error) {
	header := apidesc.Header(r, "Authorization")
	if provenPath(path) {
		headers := apidesc.HeaderValues(r, "Authorization")
		if len(headers) > 1 || (len(headers) == 1 && header == "") {
			return identity.Principal{}, nil, identity.ErrUnauthenticated
		}
	}
	if header == "" {
		p, caller, err := h.sessions.Authenticate(r)

		return p, &caller, err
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

// errNotFound is the one answer for an unknown namespace, an unknown job, a
// job of another namespace, and a job that the caller cannot read. The answer
// never tells that the job exists.
var errNotFound = errors.New("not found")

// errDamaged is the answer to a request for a job whose stored row cannot be
// read, from a caller that may read the unit of the job. The text is fixed:
// it holds no content of the row and no text of the store.
var errDamaged = errors.New("stored job is damaged")

// damagedText is the text of the 409 for a damaged job.
const damagedText = "The stored job is damaged. The server cannot read it. " +
	"Cancel the job with POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/cancel."

// refuseDamaged answers 409 for a damaged job and reports true. A handler of
// a route that does not cancel calls it first.
//
// Defense in depth: the wrapper of the route answers the same 409 before the
// handler runs. This check stays so that a new route or a changed wrapper
// never serves the stub of a damaged job. It does not rely on the wrapper.
func (h *Handler) refuseDamaged(ctx context.Context, w http.ResponseWriter, t *target) bool {
	if !t.damaged {
		return false
	}

	h.writeError(ctx, w, errDamaged)

	return true
}

// writeError answers err in the error shape of the tool-neutral APIs. The
// classifier of this API answers the errors of a job, and package problem
// answers the rest.
func (h *Handler) writeError(ctx context.Context, w http.ResponseWriter, err error) {
	problem.Writer{Logger: h.logger, KeepDenied: keepDenied, Classify: classify}.Write(ctx, w, err)
}

// keepDenied answers the denial of an approval by a person that no requirement
// of the phase holds. It names the requirements, so that the person knows what
// to ask for. The names are in the job that the person may read. Every other
// denial is the standard answer of package problem.
func keepDenied(err error) (problem.Problem, bool) {
	if errors.Is(err, job.ErrMachineNotNamed) {
		return problem.RefusedText(problem.Detail(err, job.ErrMachineNotNamed),
			http.StatusForbidden, errcode.JobNoRequirement), true
	}

	if errors.Is(err, job.ErrNoRequirement) {
		return problem.RefusedText(problem.Detail(err, job.ErrNoRequirement),
			http.StatusForbidden, errcode.JobNoRequirement), true
	}

	return problem.Pass()
}

// classify returns the answer to an error of the jobs API, and false for an
// error that it does not know. Package problem answers a denial before this
// classifier runs, and the other shared refusals in the same words for every
// API.
func classify(err error) (problem.Problem, bool) {
	if p, ok := classifyLookup(err); ok {
		return p, ok
	}
	if p, ok := classifyUnstoredOne(err); ok {
		return p, ok
	}
	if p, ok := classifyUnstoredTwo(err); ok {
		return p, ok
	}

	return classifyPlan(err)
}

func classifyLookup(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, namespace.ErrNotFound), errors.Is(err, job.ErrNotFound):
		return problem.New(http.StatusNotFound, errcode.JobNotFound, errNotFound.Error()), true
	case errors.Is(err, errDamaged):
		return withDamagedUnit(problem.New(http.StatusConflict, errcode.JobDamaged, damagedText), err), true
	case errors.Is(err, errTooManyStreams):
		return problem.New(http.StatusTooManyRequests, errcode.JobLimit, errTooManyStreams.Error()), true
	case errors.Is(err, errLogNotAvailable):
		return problem.New(http.StatusNotFound, errcode.JobLogNotAvailable, errLogNotAvailable.Error()), true
	case errors.Is(err, errRecordsStopped):
		return problem.RefusedText(errRecordsStopped.Error(),
			http.StatusServiceUnavailable, errcode.JobRecordsReadStopped), true
	case errors.Is(err, errRecordsGone):
		return problem.New(http.StatusGone, errcode.JobLogGone, errRecordsGone.Error()), true
	case errors.Is(err, job.ErrNoActiveFreeze):
		return problem.New(http.StatusNotFound, errcode.JobNotFound, job.ErrNoActiveFreeze.Error()), true
	case errors.Is(err, errPageToken):
		return problem.New(http.StatusBadRequest, errcode.RequestPageTokenInvalid, err.Error()), true
	case errors.Is(err, errInvalidQuery):
		return problem.New(http.StatusBadRequest, errcode.RequestInvalidQuery, err.Error()), true
	default:
		return problem.Pass()
	}
}

func classifyUnstoredOne(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, job.ErrUnstoredNone):
		return problem.New(http.StatusNotFound, errcode.UnstoredStateNone, job.ErrUnstoredNone.Error()), true
	case errors.Is(err, workspace.ErrUnstoredLate):
		return problem.New(http.StatusConflict, errcode.UnstoredStateLate, workspace.ErrUnstoredLate.Error()), true
	case errors.Is(err, workspace.ErrUnstoredStored):
		return problem.New(http.StatusConflict, errcode.UnstoredStateStored, workspace.ErrUnstoredStored.Error()), true
	case errors.Is(err, workspace.ErrUnstoredNotHeld):
		return problem.New(
			http.StatusConflict,
			errcode.UnstoredStateNotHeld,
			workspace.ErrUnstoredNotHeld.Error(),
		), true
	case errors.Is(err, workspace.ErrUnstoredClaimed):
		return problem.New(
			http.StatusConflict,
			errcode.UnstoredStateClaimed,
			workspace.ErrUnstoredClaimed.Error(),
		), true
	case errors.Is(err, workspace.ErrUnstoredNotNext):
		return problem.New(
			http.StatusConflict,
			errcode.UnstoredStateNotNext,
			workspace.ErrUnstoredNotNext.Error(),
		), true
	case errors.Is(err, job.ErrUnstoredConflict):
		return problem.New(http.StatusConflict, errcode.UnstoredStateNotNext, job.ErrUnstoredConflict.Error()), true
	default:
		return problem.Pass()
	}
}

func classifyUnstoredTwo(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, job.ErrUnstoredTooLarge), errors.Is(err, workspace.ErrTooLarge):
		return problem.New(http.StatusRequestEntityTooLarge, errcode.StateVersionTooLarge, err.Error()), true
	case errors.Is(err, workspace.ErrLocked):
		return problem.New(http.StatusConflict, errcode.StateVersionUploadLocked, workspace.ErrLocked.Error()), true
	case errors.Is(err, errUnstoredBody), errors.Is(err, workspace.ErrInvalidState):
		return problem.New(http.StatusBadRequest, errcode.RequestBodyInvalid, err.Error()), true
	case errors.Is(err, errUnstoredGuard):
		return problem.New(http.StatusServiceUnavailable, errcode.GateUnavailable, errUnstoredGuard.Error()), true
	default:
		return problem.Pass()
	}
}

// classifyStart maps the refusals of a request to start a job.
func classifyStart(err error) (problem.Problem, bool) {
	switch {
	case errors.Is(err, errRefProtectedField):
		return problem.RefusedText("Unknown field refProtected. The server sets this fact.",
			http.StatusBadRequest, errcode.JobInvalid), true
	case errors.Is(err, errDeliveryField):
		return problem.RefusedText("Unknown field delivery. The settings of the unit give the delivery "+
			"(writeBack.delivery).", http.StatusBadRequest, errcode.JobInvalid), true
	case errors.Is(err, errBody):
		return problem.Refused(err, http.StatusBadRequest, errcode.RequestBodyInvalid), true
	case errors.Is(err, idempotency.ErrInvalidKey):
		return problem.Refused(err, http.StatusBadRequest, errcode.RequestIdempotencyKeyInvalid), true
	case errors.Is(err, job.ErrKeyConflict):
		return problem.Refused(err, http.StatusUnprocessableEntity, errcode.RequestIdempotencyKeyReused), true
	case errors.Is(err, namespace.ErrFenced):
		return problem.Refused(err, http.StatusConflict, errcode.NamespaceFenced), true
	// Both are an ErrUnsupported, so they come before classifyJobRefusal. The
	// text names each missing part. The code names the first one.
	case errors.Is(err, job.ErrNoSource):
		return problem.Refused(err, http.StatusUnprocessableEntity, errcode.JobNoSource), true
	case errors.Is(err, job.ErrNoResourceClaim):
		return problem.Refused(err, http.StatusUnprocessableEntity, errcode.JobNoResourceClaim), true
	default:
		// Before classifyJobRefusal: an UnmatchedError is a job.ErrInvalid too.
		if p, ok := classifyRedaction(err); ok {
			return p, true
		}

		return classifyExecution(err)
	}
}

// classifyExecution maps a refusal of the execution settings of the unit. Any other error
// goes on to classifyJobRefusal.
func classifyExecution(err error) (problem.Problem, bool) {
	if refused, ok := errors.AsType[*job.ExecutionRefusedError](err); ok {
		return problem.RefusedText(refused.Detail, http.StatusConflict,
			cmp.Or(errcode.ExecutionCode(refused.Reason), errcode.ExecutionInvalid)), true
	}

	return classifyJobRefusal(err)
}

// classifyJobRefusal maps the refusals that the rules of a job give. An error
// that no case knows is answered by package problem.
func classifyJobRefusal(err error) (problem.Problem, bool) {
	if p, ok := problem.UnitRefusal(err); ok {
		return p, true
	}

	switch {
	case errors.Is(err, job.ErrInvalid):
		return problem.Refused(err, http.StatusBadRequest, errcode.JobInvalid), true
	case errors.Is(err, runner.ErrPoolRequired):
		return problem.New(http.StatusConflict, errcode.RunnerPoolRequired, problem.JobPoolRequired,
			errcode.Identifier("purpose", "jobs"), errcode.Identifier("feature", poolFeature(err))), true
	case errors.Is(err, job.ErrUnsupported):
		return problem.RefusedText(problem.Detail(err, job.ErrUnsupported),
			http.StatusUnprocessableEntity, errcode.JobUnsupported), true
	case errors.Is(err, gate.ErrUnavailable):
		// The approval defaults of the unit need more than a job enforces. The
		// start fails closed, and the text names the requirement to change.
		return problem.RefusedText(problem.Detail(err, gate.ErrUnavailable),
			http.StatusServiceUnavailable, errcode.GateUnavailable), true
	case errors.Is(err, job.ErrPolicyDenied):
		return problem.Refused(err, http.StatusForbidden, errcode.JobPolicyDenied), true
	case errors.Is(err, job.ErrGateEnforced):
		return problem.Refused(err, http.StatusForbidden, errcode.JobGateEnforced), true
	case errors.Is(err, job.ErrAgentDenied):
		return problem.Refused(err, http.StatusForbidden, errcode.JobAgentDenied), true
	case errors.Is(err, errWrongState):
		// Before classifyApproval, which answers ErrFinished with job.finished.
		return problem.Refused(err, http.StatusConflict, errcode.JobWrongState), true
	case errors.Is(err, job.ErrNotRequester):
		return problem.Refused(err, http.StatusForbidden, errcode.AccessDenied), true
	}

	return classifyJobHold(err)
}

// classifyJobHold maps a freeze, a limit, a Git host and a start that needs
// code or a person. An error that no case knows goes on to classifyApproval.
func classifyJobHold(err error) (problem.Problem, bool) {
	if p, ok := problem.JobCode(err); ok {
		return p, true
	}

	switch {
	case errors.Is(err, job.ErrFrozen), errors.Is(err, job.ErrFreezeActive):
		return problem.Refused(err, http.StatusConflict, errcode.JobFrozen), true
	case errors.Is(err, job.ErrPersonNeeded):
		return problem.Refused(err, http.StatusForbidden, errcode.JobPersonNeeded), true
	case errors.Is(err, job.ErrLimit):
		return problem.Refused(err, http.StatusTooManyRequests, errcode.JobLimit), true
	}

	if p, ok := classifyGitHost(err); ok {
		return p, true
	}

	return classifyApproval(err)
}

func (h *Handler) writeJSON(ctx context.Context, w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(body); err != nil {
		h.logger.WarnContext(ctx, "write response failed", slog.String("error", err.Error()))
	}
}
