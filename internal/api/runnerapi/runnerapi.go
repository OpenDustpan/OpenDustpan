// Package runnerapi serves the server side of the runner protocol under
// /runner/v1. The tool-neutral API that people use to manage runner pools,
// join tokens and runners lives in internal/api/runnerpools.
//
// The protocol is a thin layer over the ports of package runner, package job
// and package durable: a path calls one port. A runner proves possession of
// its key on each request, and a join token authenticates a join. The runner
// never calls the REST API, and a runner key never holds an action that a
// person holds.
//
// It is an HTTP adapter with its own route table. It never imports another
// API adapter: tools share concepts through the core alone.
package runnerapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/api/refusal"
	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/internal/proxysessionsvc"
	"opendustpan.org/opendustpan/internal/recheck"
	"opendustpan.org/opendustpan/internal/sessionauth"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// ErrMissingDependency reports a Config without a required dependency.
var ErrMissingDependency = errors.New("missing dependency")

const (
	// channelHeader names the request header that says where a request came
	// from, for the audit entry.
	channelHeader = "Dustpan-Channel"
	// defaultPollInterval is the time between two tries of a claim during a
	// long poll. Other instances start operations that this instance never
	// sees, so a poll tries at least this often.
	defaultPollInterval = 5 * time.Second
)

// Config holds the dependencies of a Handler. Claimer and Sweeps are
// optional: a pool whose purpose has no claimer gets no work. Operations is
// optional: without it, a heartbeat reports no cancel and no lost claim.
// Sessions checks the console session cookie of a request with no
// Authorization header; nil accepts access tokens only.
type Config struct {
	Namespaces *namespace.Service
	Pools      runner.PoolStore
	Members    runner.MemberStore
	Handoffs   runner.SessionStore
	Claimer    job.Claimer
	Sweeps     runner.SweepClaimer
	Operations durable.Store
	// Recorder records the steps and the log chunks of a launcher. Without
	// it, the step and log paths of a job session answer not-found. A
	// Recorder needs Jobs: NewHandler refuses the one without the other.
	Recorder job.CheckedRecorder
	// Jobs reads the job of a session, for its assignment. Without it, the
	// session exchange answers not-found before it uses the handoff token.
	Jobs JobReader
	// JobBlocker applies the blocked event to the job of a refused claim.
	// Without it, the refusal is answered and the job is not changed.
	JobBlocker JobBlocker

	// JobTokens issues the job tokens of the credentials path of a job
	// session. Without it, that path answers not-found. JobTokens needs Jobs
	// and Starters: NewHandler refuses the one without the other two.
	JobTokens *jobtoken.Service
	// Starters reads the record of the principal that started a job. The
	// credentials path resolves the starter of the job before it issues the
	// token of its step.
	Starters StarterRecords
	// Forges opens the forge connection of the code location of a job, for
	// the git credential of a step of a pool with the git credential mode
	// forge. Nil means this server gives no git credential.
	Forges ForgeConnections
	// Profiles opens the profiles of a job for its tool steps. Without it, the
	// credentials path fails for a job that fixed a profile.
	Profiles JobProfiles

	Authenticator identity.Authenticator
	Authorizer    identity.Authorizer
	// Audit keeps the entries of the requests that the Authorizer refuses. Nil
	// writes none.
	Audit audit.Store
	// OnAuditFailure, when set, counts failures to write a refusal or a
	// handoff replacement entry.
	OnAuditFailure func()
	// DenialLimiter bounds the audit entries of refused requests. The server
	// gives every adapter the same limiter, so its bound on keys holds for all
	// of them. Nil means a limiter of this handler only.
	DenialLimiter *denylimit.Limiter
	// OnHandoffRefusalSuppressed, when set, runs once for each refused handoff
	// token whose audit entry the DenialLimiter dropped, so the server can
	// count it. The refusal itself is not dropped.
	OnHandoffRefusalSuppressed func()
	Sessions                   *sessionauth.Checker
	Logger                     *slog.Logger

	// Release is the release of this server. A runner of another release
	// than the skew allows gets version-unsupported.
	Release runner.Release
	// ServerURL is the public URL of the server, as a runner writes it in
	// the join challenge.
	ServerURL string
	// Now is the clock of this instance. Nil takes time.Now. The handler uses
	// each time in UTC at millisecond precision.
	Now func() time.Time
	// PollInterval is the time between two tries of a claim in a long poll.
	// Zero takes five seconds.
	PollInterval time.Duration
	// Stopping is closed when the HTTP server of this instance shuts down.
	// Then each waiting poll answers 204 at once: a shutdown waits for the
	// open requests and does not cancel them. A poll that comes later takes no
	// claim. Nil never ends a poll.
	Stopping <-chan struct{}
	// Plans stores the plan of a plan phase. Without it, the upload and the
	// commit of a plan answer not-found. Plans needs Jobs: NewHandler refuses
	// the one without the other.
	Plans job.PlanRecorder
	// Artifacts opens the parts of the plan that an apply phase applies.
	// Without it, the read of a plan part answers not-found. Artifacts needs
	// Jobs too.
	Artifacts job.ArtifactReader
	// Sources reads the code of the jobs. Without it, the source path answers
	// source-failed for a job that names a commit.
	Sources SourceReader
	// Proxies serves the proxy session of a job proxy: its assignment and the
	// upstream credential of the pool. Without it, the paths of the job proxy
	// answer not-found.
	Proxies *proxysessionsvc.Service
	// Claims stores the apply claims of the claim routes. Without it, the
	// claim routes are not registered and both paths answer 404 from the
	// mux. A registry needs Workspaces and Versions; see
	// workspace.NewClaimRegistry.
	Claims *workspace.ClaimRegistry
	// Unstored stores the recovery files of changing steps. Without it, the
	// upload answers not-found and a finish that reports a recovery file is
	// refused.
	Unstored UnstoredRecorder
}

// UnstoredKept is one recovery file upload from a launcher session.
type UnstoredKept struct {
	Claim     job.PhaseClaim
	Unit      identity.Object
	SessionID string
	Step      string
	Body      []byte
	SignedSHA []byte
}

// UnstoredRecorder stores and verifies the recovery files of changing steps.
type UnstoredRecorder interface {
	PutKept(ctx context.Context, in UnstoredKept) (job.UnstoredReceipt, error)
	PutLost(
		ctx context.Context, pc job.PhaseClaim, sessionID, step string, report job.UnstoredState,
	) (job.UnstoredReceipt, error)
	CheckFinishKept(ctx context.Context, pc job.PhaseClaim, step string, report job.UnstoredState) error
}

// JobReader is the part of job.Store that the session exchange needs.
type JobReader interface {
	// Get returns the job id, or job.ErrNotFound.
	Get(ctx context.Context, id job.ID) (job.Job, error)
}

// JobBlocker moves the job of a refused claim to blocked. The job claimer
// implements it.
type JobBlocker = job.Blocker

// StarterRecords reads the records of the principals by their stable ID. The
// credentials path reads the principal that started the job by the ID that the
// job stores, so the token names the record that the store keeps. A subject is
// a label: a principal that someone made again with the same subject has
// another ID and is not the starter.
type StarterRecords interface {
	// GetPrincipal returns the live principal with the ID, or
	// principal.ErrNotFound for an ID that no live principal has.
	GetPrincipal(ctx context.Context, id string) (principal.Principal, error)
}

// Handler serves the runner protocol. The 429 for a second concurrent poll
// of one runner holds for each server instance.
type Handler struct {
	namespaces *namespace.Service
	pools      runner.PoolStore
	members    runner.MemberStore
	handoffs   runner.SessionStore
	// handoffCheck is the read-only check of a handoff token. It is the same
	// store as handoffs: validate refuses a Handoffs store that lacks it.
	handoffCheck handoffTokenChecker
	claimer      job.Claimer
	sweeps       runner.SweepClaimer
	operations   durable.Store
	recorder     job.CheckedRecorder
	jobs         JobReader
	jobBlocker   JobBlocker
	tokens       *jobtoken.Service
	starters     StarterRecords
	// forges opens the forge connection of a job for the git credential of a
	// step, or is nil when the server gives none.
	forges ForgeConnections
	// profiles opens the profiles of a job, or is nil.
	profiles JobProfiles
	// authorizer checks that the starter of a job still holds the grant to
	// run it, before the credentials path issues a token.
	authorizer identity.Authorizer
	audit      audit.Store
	onAuditErr func()
	// limiter bounds the audit entries of refused handoff tokens.
	limiter             *denylimit.Limiter
	onHandoffSuppressed func()
	// refusals writes the audit entries of the refused log chunks, through
	// limiter.
	refusals  *refusal.Recorder
	logger    *slog.Logger
	release   runner.Release
	serverURL string
	now       func() time.Time
	interval  time.Duration
	// stopping is closed when the HTTP server shuts down, or is nil.
	stopping      <-chan struct{}
	pollRate      *limiter
	sessionRate   *limiter
	handoffRate   *limiter
	polls         sync.Map
	ignored       ignoredLog
	mux           *patternMux
	routes        []Route
	plans         job.PlanRecorder
	artifacts     job.ArtifactReader
	sources       *jobSources
	proxies       *proxysessionsvc.Service
	claims        *workspace.ClaimRegistry
	authenticator identity.Authenticator
	unstored      UnstoredRecorder
}

// handlerClock returns the clock of the handler. The store keeps a time at
// millisecond precision. The clock of the handler gives the same precision, so
// the answer of a create or a change holds the time that a later read gives.
func (cfg Config) handlerClock() func() time.Time {
	clock := cfg.Now
	if clock == nil {
		clock = time.Now
	}

	return func() time.Time { return clock().UTC().Truncate(time.Millisecond) }
}

// pollInterval returns the time between two looks for a job in one poll.
func (cfg Config) pollInterval() time.Duration {
	if cfg.PollInterval <= 0 {
		return defaultPollInterval
	}

	return cfg.PollInterval
}

// handoffTokenChecker is the read-only check of a handoff token. The session
// stores implement it next to runner.SessionStore, and the exchange needs both.
// The handler defines the interface, not the runner package, because the SDK
// surface of the runner package holds no new type for it.
type handoffTokenChecker interface {
	// CheckHandoffToken reports whether OpenSession would accept the handoff
	// token whose secret has the hash sha256, for a session of the given
	// kind, at now. It changes nothing and stores no nonce. It returns nil
	// for a token that may open a session, and the errors of OpenSession
	// for any other: ErrNotFound for an unknown hash and for a token of
	// another kind, ErrTokenUsed and ErrTokenExpired, and ErrClaimLost. The
	// handler calls it before UseNonce, so that only a token that is live
	// keeps a nonce row.
	CheckHandoffToken(ctx context.Context, sha256 string, kind runner.SessionKind, now time.Time) error
}

// hasHandoffCheck reports whether s is a session store that implements the
// handoff token check.
func hasHandoffCheck(s runner.SessionStore) bool {
	_, ok := s.(handoffTokenChecker)

	return ok
}

// validate returns ErrMissingDependency when cfg lacks a required dependency.
func (cfg Config) validate() error {
	switch {
	case cfg.Audit == nil:
		return fmt.Errorf("%w: audit store", ErrMissingDependency)
	case cfg.Namespaces == nil:
		return fmt.Errorf("%w: namespace service", ErrMissingDependency)
	case cfg.Pools == nil:
		return fmt.Errorf("%w: runner pool store", ErrMissingDependency)
	case cfg.Members == nil:
		return fmt.Errorf("%w: runner member store", ErrMissingDependency)
	case !hasHandoffCheck(cfg.Handoffs):
		// The exchange checks the handoff token before it keeps a nonce, so a
		// store without the check runs no exchange.
		return fmt.Errorf("%w: runner session store with a handoff token check", ErrMissingDependency)
	case cfg.Authenticator == nil:
		return fmt.Errorf("%w: authenticator", ErrMissingDependency)
	case cfg.Authorizer == nil:
		return fmt.Errorf("%w: authorizer", ErrMissingDependency)
	case cfg.Logger == nil:
		return fmt.Errorf("%w: logger", ErrMissingDependency)
	case cfg.ServerURL == "":
		return fmt.Errorf("%w: server URL", ErrMissingDependency)
	case cfg.Recorder != nil && cfg.Jobs == nil:
		// A recorder with no job reader would let a step end skip the check of
		// its phase, so the server does not start.
		return fmt.Errorf("%w: job reader, which a recorder needs", ErrMissingDependency)
	}

	return cfg.validateJobTokens()
}

// validateJobTokens returns ErrMissingDependency when cfg has a job token
// issuer and lacks what the issuer reads: the job of the session for its unit
// and its steps, and the record of the starter that the token names.
func (cfg Config) validateJobTokens() error {
	switch {
	case cfg.JobTokens != nil && cfg.Jobs == nil:
		return fmt.Errorf("%w: job reader, which the job token issuer needs", ErrMissingDependency)
	case cfg.JobTokens != nil && cfg.Starters == nil:
		return fmt.Errorf("%w: starter records, which the job token issuer needs", ErrMissingDependency)
	}

	return nil
}

// validatePlans returns ErrMissingDependency when cfg has a plan dependency and
// no job reader: a plan call would not check its phase.
func (cfg Config) validatePlans() error {
	if (cfg.Plans != nil || cfg.Artifacts != nil) && cfg.Jobs == nil {
		return fmt.Errorf("%w: job reader, which the plan calls need", ErrMissingDependency)
	}

	return nil
}

// denials returns the limiter of the audit entries of refusals, and the
// recorder of the refused log chunks. DenialLimiter nil takes a limiter of this
// handler only. The recorder shares the limiter with the other refusals, so a
// launcher that repeats a refused chunk writes one entry for each window.
func (cfg Config) denials() (*denylimit.Limiter, *refusal.Recorder, error) {
	limiter := cfg.DenialLimiter
	if limiter == nil {
		limiter = denylimit.New(denylimit.Config{Window: 0, MaxKeys: 0, MaxFlush: 0, MaxKeysPerPrincipal: 0, Now: nil})
	}

	r, err := refusal.New(cfg.Authorizer, cfg.Audit, cfg.Namespaces, cfg.Logger, cfg.OnAuditFailure)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: refusal recorder: %w", ErrMissingDependency, err)
	}

	return limiter, r.WithLimiter(limiter).WithSurface("runner"), nil
}

// NewHandler returns a Handler. Every Config field except Claimer, Sweeps,
// Operations, Recorder, Jobs, JobTokens, Starters, Sessions, Now and
// PollInterval is required.
func NewHandler(cfg Config) (*Handler, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}

	// Defense in depth: validate refuses a nil audit store first; the refusal
	// recorder checks its dependencies too, so that no log refusal goes
	// unrecorded when a new caller skips validate. No input reaches this check
	// past validate; TestDenialsRefusesNoAuditStore covers the denials layer.
	limiter, refusals, err := cfg.denials()
	if err != nil {
		return nil, err
	}

	if err := cfg.validatePlans(); err != nil {
		return nil, err
	}

	now := cfg.handlerClock()

	h := &Handler{
		namespaces:          cfg.Namespaces,
		pools:               cfg.Pools,
		members:             cfg.Members,
		handoffs:            cfg.Handoffs,
		handoffCheck:        nil,
		claimer:             cfg.Claimer,
		sweeps:              cfg.Sweeps,
		operations:          cfg.Operations,
		recorder:            cfg.Recorder,
		jobs:                cfg.Jobs,
		jobBlocker:          cfg.JobBlocker,
		tokens:              cfg.JobTokens,
		starters:            cfg.Starters,
		forges:              cfg.Forges,
		profiles:            cfg.Profiles,
		authorizer:          cfg.Authorizer,
		logger:              cfg.Logger,
		audit:               cfg.Audit,
		onAuditErr:          cfg.OnAuditFailure,
		limiter:             limiter,
		onHandoffSuppressed: cfg.OnHandoffRefusalSuppressed,
		refusals:            refusals,
		release:             cfg.Release,
		serverURL:           cfg.ServerURL,
		now:                 now,
		interval:            cfg.pollInterval(),
		stopping:            cfg.Stopping,
		pollRate:            newLimiter(pollLimit),
		sessionRate:         newLimiter(sessionLimit),
		handoffRate:         newLimiter(handoffLimit),
		polls:               sync.Map{},
		ignored:             ignoredLog{mu: sync.Mutex{}, seen: nil},
		mux:                 newPatternMux(),
		routes:              nil,
		plans:               cfg.Plans,
		artifacts:           cfg.Artifacts,
		sources:             newJobSources(cfg.Sources),
		proxies:             cfg.Proxies,
		claims:              cfg.Claims,
		authenticator:       cfg.Authenticator,
		unstored:            cfg.Unstored,
	}

	if err := h.setHandoffCheck(cfg.Handoffs); err != nil {
		return nil, err
	}

	h.routes = h.buildRoutes()
	for _, route := range h.routes {
		h.mux.HandleFunc(route.Method+" "+route.Path, h.enforce(route))
	}

	return h, nil
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Dustpan-Release", h.release.String())
	recheck.AnswerWith(r.Context(), h.writeError)
	h.mux.ServeHTTP(w, r)
}

// setHandoffCheck sets the handoff token check of h to the one of the session
// store s.
//
// Defense in depth: validate refuses a store without the check too. This check
// stays so that a caller that skips validate cannot get a handler without it.
func (h *Handler) setHandoffCheck(s runner.SessionStore) error {
	check, ok := s.(handoffTokenChecker)
	if !ok {
		return fmt.Errorf("%w: handoff token check", ErrMissingDependency)
	}

	h.handoffCheck = check

	return nil
}
