package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/api/runnerpools"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/claimplan"
	"opendustpan.org/opendustpan/internal/proxysessionsvc"
	"opendustpan.org/opendustpan/internal/runnersvc"
	"opendustpan.org/opendustpan/internal/serviceclass"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/stack"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// RunnerStores are the ports of runner pools, runners, join tokens, job
// sessions and sweep claims. Both SQL adapters serve them from the same
// database connection as the other ports.
type RunnerStores interface {
	runner.PoolStore
	runner.MemberStore
	runner.SessionStore
	runner.SweepClaimStore
}

// WithRunners sets the stores of the runner protocol. With them and a public
// URL (WithPublicURL), the server serves the runner protocol under
// /runner/v1 and the management API under /api/dustpan/v1/namespaces. Without them, the
// server serves neither.
func WithRunners(s RunnerStores) Option {
	return func(o *settings) { o.runners = s }
}

// JobClaimerFunc builds the claimer that a poll of a runner of a pool for jobs
// calls. The server gives it the guard of the gates of its gate store, which
// the claimer asks at each claim (see job.NewClaimer). When the store keeps
// no gates, the state.write gates are off, and the guard finds no gate on any
// unit, as the tool adapters check no write. The guard is never nil.
type JobClaimerFunc func(gates job.GateGuard) job.Claimer

// WithJobClaimer sets the function that builds the claimer that a poll of a
// runner of a pool for jobs calls. Without it, a poll of such a runner finds
// no work.
func WithJobClaimer(build JobClaimerFunc) Option {
	return func(o *settings) { o.jobClaimer = build }
}

// claimGuard is the guard of the gates that the claimer of the runner
// protocol asks at each claim. It follows the rule of the state.write gates
// of the tool adapters: with the gates on, it is the guard that the start of
// a job asks, so the claim and the start meet the same gates. With the gates
// off, offReason names why, and no gate covers a unit.
type claimGuard struct {
	gates     jobGates
	offReason string
}

// Enforced implements job.GateGuard.
func (g claimGuard) Enforced(ctx context.Context, unit identity.Object) ([]job.EnforcedGate, error) {
	if g.offReason != "" {
		return nil, nil
	}

	return g.gates.Enforced(ctx, unit)
}

// MissingParts implements job.GateGuard. The mode of the gates does not change
// the answer: a part is missing also when no gate covers a unit.
func (g claimGuard) MissingParts() error {
	return g.gates.MissingParts()
}

// claimGates returns the guard of the claimer under the rule of gates. A
// store that keeps gates with a part missing is an error, so the server does
// not start, as for the tool adapters.
func claimGates(cfg *settings, gates stateWriteGates) (claimGuard, error) {
	none := jobGates{snapshots: nil, members: inventoryFacts{reader: nil, ids: nil, deleted: nil}}

	if eff := gates.effective(); eff.Mode == stategate.ModeOff {
		return claimGuard{gates: none, offReason: eff.Reason}, nil
	}

	store, ok := cfg.namespaceStore.(gate.Store)

	// Defense in depth: newStateWriteGates refuses a store that keeps gates
	// with no inventory reader. This check stays so that the claimer never
	// runs with gates on and no store of gates. It does not rely on that
	// check.
	if !ok || cfg.inventoryReader == nil || gates.svc == nil {
		return claimGuard{gates: none, offReason: ""}, fmt.Errorf("%w: %w", ErrMissingOption, errGateParts)
	}

	return claimGuard{gates: jobGates{snapshots: store, members: newInventoryFacts(cfg)}, offReason: ""}, nil
}

// newClaimRegistry builds the registry of apply claims over the workspace
// store, the state store and the claim store. A store that WithWorkspaceStore
// sets and that does not implement workspace.ClaimStore gets no claim routes;
// a built-in store always keeps claims.
func newClaimRegistry(cfg *settings, svc services, store workspace.ClaimStore) (*workspace.ClaimRegistry, error) {
	plans, err := newClaimPlans(cfg, svc)
	if err != nil {
		return nil, err
	}

	var manual workspace.ManualLocks
	if svc.manualLocks != nil {
		manual = svc.manualLocks
	}

	// A store that reports soft-deleted workspaces gives a deleted workspace
	// the answer 410; any other store answers 404 for it.
	var deleted workspace.ClaimDeleted
	if d, ok := store.(workspace.ClaimDeleted); ok {
		deleted = d
	}

	// The take of a job and the leases must use one clock, so a store that cannot read
	// the clock of its database gets no registry.
	clock, ok := store.(blob.DatabaseClock)
	if !ok {
		return nil, fmt.Errorf("%w: the claim store cannot read the clock of the database", ErrMissingOption)
	}

	// Without a job store the server issues no job token, so no job registers a
	// claim. The registry then refuses each claim of a job token.
	var checkApplyJob func(context.Context, string, workspace.ID) error
	if cfg.jobStore != nil {
		checkApplyJob = applyJobs{jobs: cfg.jobStore}.CheckApplyJob
	}

	config := workspace.ClaimRegistryConfig{
		Workspaces:    cfg.workspaceStore,
		Versions:      cfg.stateStore,
		Deleted:       deleted,
		Manual:        manual,
		Plans:         nil,
		CheckApplyJob: checkApplyJob,
		Store:         store,
		Clock:         clock,
		Now:           cfg.now,
		Lease:         cfg.claimTiming.lease,
	}

	// A nil reader in the field would not be a nil port, so the field stays unset.
	if plans != nil {
		config.Plans = plans
	}

	registry, err := workspace.NewClaimRegistry(config)
	if err != nil {
		return nil, fmt.Errorf("claim registry: %w", err)
	}

	return registry, nil
}

// newClaimPlans builds the reader of the stored plans for the claims. It
// returns nil for a server that keeps no jobs or cannot read their stored
// plans: nothing then proves a plan, so each claim of a job takes turns.
func newClaimPlans(cfg *settings, svc services) (*claimplan.Reader, error) {
	var none *claimplan.Reader

	if cfg.jobStore == nil {
		return none, nil
	}

	parts, ok, err := newJobArtifactReader(svc, cfg)
	if err != nil {
		return none, err
	}

	if !ok {
		return none, nil
	}

	reader, err := claimplan.New(cfg.jobStore, parts, cfg.logger)
	if err != nil {
		return none, fmt.Errorf("claim plans: %w", err)
	}

	return reader, nil
}

// newClaims builds the claim registry. The claim routes need a workspace
// store that keeps claims and a state store. Without them it returns a nil
// registry, and both claim paths answer 404 from the mux.
func newClaims(cfg *settings, svc services) (*workspace.ClaimRegistry, error) {
	var none *workspace.ClaimRegistry

	store, ok := cfg.workspaceStore.(workspace.ClaimStore)
	if !ok || cfg.stateStore == nil {
		return none, nil
	}

	return newClaimRegistry(cfg, svc, store)
}

// WithJobRecorder sets the recorder that the steps and the log chunks of a
// launcher call. It replaces the recorder that the server builds itself
// (see newDurableRecorder). The session exchange also needs WithJobStore.
func WithJobRecorder(r job.CheckedRecorder) Option {
	return func(o *settings) { o.jobRecorder = r }
}

// hasSweepStores reports whether the server has the sweep store, the blob
// store, the durable store and the secret key store. Without them the sweep
// pool gets no work and the report route answers not-found.
func hasSweepStores(cfg *settings, svc services) bool {
	return cfg.scanStore != nil && cfg.blobStore != nil && cfg.durableStore != nil && svc.secrets != nil
}

// sweepStoreCount is the number of stores that a sweep claimer needs: the scan
// store, the blob store, the durable store and the secret key store.
const sweepStoreCount = 4

// logMissingSweepStores logs one startup warning that names each store that a
// sweep claimer needs but the server did not get.
func logMissingSweepStores(cfg *settings, svc services) {
	missing := make([]string, 0, sweepStoreCount)
	if cfg.scanStore == nil {
		missing = append(missing, "scan")
	}

	if cfg.blobStore == nil {
		missing = append(missing, "blob")
	}

	if cfg.durableStore == nil {
		missing = append(missing, "durable")
	}

	if svc.secrets == nil {
		missing = append(missing, "secret")
	}

	if len(missing) == 0 {
		return
	}

	cfg.logger.Warn("sweep claimer not built: missing stores", slog.String("missing", strings.Join(missing, ", ")))
}

// sweepClaimerSlot holds the sweep claimer of the server. Its claimer is nil
// when the server lacks a store that a sweep needs.
type sweepClaimerSlot struct {
	claimer runner.SweepClaimer
}

// newSweepClaimerSlot builds the sweep claimer over the stores of the server,
// or returns an empty slot when the server lacks one of them.
func newSweepClaimerSlot(cfg *settings, svc services) (sweepClaimerSlot, error) {
	if !hasSweepStores(cfg, svc) {
		logMissingSweepStores(cfg, svc)
		return sweepClaimerSlot{claimer: nil}, nil
	}

	entries, err := auditStoreOf(cfg)
	if err != nil {
		return sweepClaimerSlot{claimer: nil}, err
	}

	server, err := serverAuditOf(cfg.namespaceStore)
	if err != nil {
		return sweepClaimerSlot{claimer: nil}, err
	}

	scopes := newSweepScopeReader(cfg.runners, svc.namespaces)
	denials := newSweepDenials(entries, cfg.now, cfg.logger).
		withServer(server).
		withHome(&sweepHome{operations: cfg.durableStore, scopes: scopes})
	states := newSweepStateStore(cfg.scanStore, cfg.now, denials)
	reports := newSweepReportStore(sweepReportPorts{
		blobs: cfg.blobStore, secrets: svc.secrets, scans: cfg.scanStore, operations: cfg.durableStore,
		pools: cfg.runners,
	}, denials)

	operations := sweepOperations{Store: cfg.durableStore, claims: cfg.runners}

	built, err := runner.NewSweepClaimer(
		operations, scopes, reports, states, runner.WithSweepClaimerLogger(cfg.logger),
	)
	if err != nil {
		return sweepClaimerSlot{claimer: nil}, fmt.Errorf("sweep claimer: %w", err)
	}

	return sweepClaimerSlot{claimer: built}, nil
}

// sweepOperations is the runner.SweepOperationStore of the server: the sweep
// claim of the runner stores, which reads the pool and checks the fence in the
// claim transaction, and the durable store for the moves after the claim.
// Both SQL adapters serve the two from one database.
type sweepOperations struct {
	durable.Store

	claims runner.SweepClaimStore
}

// ClaimSweep implements runner.SweepOperationStore.
func (o sweepOperations) ClaimSweep(
	ctx context.Context, pool string, req durable.ClaimRequest, fence namespace.Fence,
) (durable.Operation, error) {
	op, err := o.claims.ClaimSweep(ctx, pool, req, fence)
	if err != nil {
		return durable.Operation{}, fmt.Errorf("claim the sweep of pool %s: %w", pool, err)
	}

	return op, nil
}

// wireClaimerGate gives the claimer its apply gate, so that its Finish denies
// an apply without a claim even when the session layer is removed.
//
// Defense in depth: the job layer denies the record and the end of an apply
// phase without an accepted claim too. The session layer does not rely on it.
// A claimer that cannot take the gate is an error, not a skip.
func wireClaimerGate(claimer job.Claimer, applyGate job.ApplyClaimGate, denials job.DenialAuditor) error {
	dc, ok := claimer.(*job.DurableClaimer)
	if !ok {
		return errClaimerNoApplyGate
	}

	job.WithApplyDenialAudit(denials)(dc)

	if err := dc.UseApplyGate(applyGate); err != nil {
		return fmt.Errorf("give the claimer its apply gate: %w", err)
	}

	return nil
}

// wireStarterClasses gives the claimer the reader of the classification of the
// starter of a job. A server whose store cannot read it is an error, not a
// skip: the claimer would refuse each job that has a starter.
func wireStarterClasses(cfg *settings, claimer job.Claimer) error {
	classes, ok := cfg.namespaceStore.(serviceclass.ClassReader)
	if !ok {
		return errStoreNoStarterClasses
	}

	dc, ok := claimer.(*job.DurableClaimer)
	if !ok {
		return errClaimerNoStarterClasses
	}

	job.WithStarterClasses(classes)(dc)

	return nil
}

// wireOtherRunners gives the claimer the runners of the server, so that a phase
// that a runner refused goes first to another runner. A server with no runner
// stores has no runner that refuses a phase.
func wireOtherRunners(cfg *settings, claimer job.Claimer) error {
	dc, ok := claimer.(*job.DurableClaimer)
	if !ok || cfg.runners == nil {
		return nil
	}

	if err := dc.UseOtherRunners(runnersvc.NewOtherRunners(cfg.runners, cfg.now)); err != nil {
		return fmt.Errorf("give the claimer the other runners: %w", err)
	}

	return nil
}

// wireRemainingResources gives the claimer the count of the resources that a destroy
// left. A server that has no reader of the state of a tool is an error, not a skip: the
// claimer would end each destroy job failed.
func wireRemainingResources(cfg *settings, svc services, claimer job.Claimer) error {
	dc, ok := claimer.(*job.DurableClaimer)
	if !ok || svc.updates == nil || svc.workspaces == nil {
		return errNoRemainingResources
	}

	count := unitResources{
		units: jobUnits{facts: newInventoryFacts(cfg)}, stacks: svc.updates, workspaces: svc.workspaces,
	}

	if err := dc.UseRemainingResources(count); err != nil {
		return fmt.Errorf("give the claimer the count of the remaining resources: %w", err)
	}

	return nil
}

// wireEncryptionFinder gives the claimer the read of the stored state that fills a
// missing encryption record.
func wireEncryptionFinder(claimer job.Claimer, workspaces *workspace.Service) error {
	dc, ok := claimer.(*job.DurableClaimer)
	if !ok {
		return errClaimerNoApplyGate
	}

	if err := dc.UseEncryptionFinder(encryptionFinder(workspaces)); err != nil {
		return fmt.Errorf("give the claimer its encryption finder: %w", err)
	}

	return nil
}

// clientEncryptionReader fills a missing encryption record from the stored state.
// workspace.Service implements it.
type clientEncryptionReader interface {
	FindClientEncryption(ctx context.Context, id workspace.ID, fence namespace.Fence) error
}

// encryptionFinder returns the read of the stored state of a workspace. Only a workspace
// has an encryption record, so a unit of another tool ends the claim, and so does a state
// that cannot give the answer.
func encryptionFinder(
	workspaces clientEncryptionReader,
) func(ctx context.Context, unit identity.Object, fence namespace.Fence) error {
	return func(ctx context.Context, unit identity.Object, fence namespace.Fence) error {
		if unit.Tool() != opentofuTool {
			return fmt.Errorf("%w: a unit of the tool %q has no encryption record",
				job.ErrStateEncryptionUnknown, unit.Tool())
		}

		err := workspaces.FindClientEncryption(ctx, workspace.ID(unit.UnitID()), fence)
		if errors.Is(err, workspace.ErrContentUnusable) {
			return fmt.Errorf("%w: %w", job.ErrStateEncryptionUnknown, err)
		}

		if err != nil {
			return fmt.Errorf("read the stored state of the workspace: %w", err)
		}

		return nil
	}
}

// newJobClaimer builds the claimer of runner jobs with its apply gate, and
// returns it as the blocker of the job of a refused claim too. A server with
// no claimer function returns nil for both. A server that keeps claims refuses
// a claimer that cannot block, and every server refuses a claimer that cannot
// take the apply gate or the reader of the classification of a starter.
func newJobClaimer(cfg *settings, svc services, claims *workspace.ClaimRegistry) (jobClaiming, error) {
	none := jobClaiming{claimer: nil, blocker: nil}

	if cfg.jobClaimer == nil {
		return none, nil
	}

	guard, err := claimGates(cfg, svc.stateWrite)
	if err != nil {
		return none, err
	}

	claimer := cfg.jobClaimer(guard)

	blocker, ok := claimer.(job.Blocker)
	if !ok && claims != nil {
		return none, fmt.Errorf("runner api: %w", errClaimerCannotBlock)
	}

	denials, ok := cfg.namespaceStore.(job.DenialAuditor)
	if !ok {
		return none, fmt.Errorf("runner api: %w", errClaimerNoDenialAudit)
	}

	applyGate := runnerapi.NewApplyClaimGate(cfg.jobStore, cfg.durableStore, claims, cfg.now)
	if gateErr := wireClaimerGate(claimer, applyGate, denials); gateErr != nil {
		return none, fmt.Errorf("runner api: %w", gateErr)
	}

	if err := wireStarterClasses(cfg, claimer); err != nil {
		return none, fmt.Errorf("runner api: %w", err)
	}

	if err := wireOtherRunners(cfg, claimer); err != nil {
		return none, fmt.Errorf("runner api: %w", err)
	}

	if err := wireRemainingResources(cfg, svc, claimer); err != nil {
		return none, fmt.Errorf("runner api: %w", err)
	}

	if findErr := wireEncryptionFinder(claimer, svc.workspaces); findErr != nil {
		return none, fmt.Errorf("runner api: %w", findErr)
	}

	return jobClaiming{claimer: claimer, blocker: blocker}, nil
}

// jobClaiming is the claimer of runner jobs and the blocker of the job of a
// refused claim. Both are nil on a server with no claimer function.
type jobClaiming struct {
	claimer job.Claimer
	blocker job.Blocker
}

// setStepReaders sets the readers of the source and of the profiles of a step.
func setStepReaders(config *runnerapi.Config, cfg *settings, svc services) error {
	if err := setSourceReader(config, cfg, svc); err != nil {
		return err
	}

	return setJobProfiles(config, svc, cfg)
}

// newRunnerHandler builds the runner protocol and the runner management API,
// or returns nil when the server has no runner stores or no public URL. The
// join challenge names the public URL without a trailing slash, so a runner
// cannot join without it.
func newRunnerHandler(
	cfg *settings, svc services, onFailure func(), proxies *proxysessionsvc.Service,
) (http.Handler, error) {
	neutralAudit, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	publicURL := strings.TrimRight(strings.TrimSpace(cfg.publicURL), "/")
	if cfg.runners == nil || publicURL == "" {
		return nil, nil //nolint:nilnil // No runner protocol: the server has no runner stores or no public URL.
	}

	release := runnerRelease(cfg.version)

	// The claimer gets the guard of the rule of the state.write gates, the
	// rule of the tool adapters.
	claims, err := newClaims(cfg, svc)
	if err != nil {
		return nil, err
	}

	claiming, err := newJobClaimer(cfg, svc, claims)
	if err != nil {
		return nil, err
	}

	claimer, blocker := claiming.claimer, claiming.blocker

	applyGate := runnerapi.NewApplyClaimGate(cfg.jobStore, cfg.durableStore, claims, cfg.now)

	deps, err := sessionDepsOf(cfg, svc, applyGate)
	if err != nil {
		return nil, err
	}

	sweeps, err := newSweepClaimerSlot(cfg, svc)
	if err != nil {
		return nil, err
	}

	// A server with no Git host service gives a nil interface, so that the
	// protocol sees no opener of forge connections and gives no git credential.

	config := runnerapi.Config{
		Namespaces: svc.namespaces, Pools: cfg.runners, Members: cfg.runners, Handoffs: cfg.runners,
		Claimer: claimer, Sweeps: sweeps.claimer, Operations: cfg.durableStore,
		Recorder: deps.recorder, Jobs: cfg.jobStore, Authenticator: cfg.authenticator,
		Authorizer: cfg.authorizer, Sessions: cfg.sessionCookies, Logger: cfg.logger, Release: release,
		ServerURL: publicURL, Now: cfg.now, PollInterval: 0, Stopping: cfg.pollStop.ch,
		Audit: neutralAudit, OnAuditFailure: onFailure, DenialLimiter: cfg.denialLimiter,
		Plans: deps.plans.plans, Artifacts: deps.plans.artifacts, Sources: nil, OnHandoffRefusalSuppressed: nil,
		JobTokens: deps.issuer.tokens, Starters: deps.issuer.starters, Proxies: proxies,
		Claims: claims, JobBlocker: blocker, Forges: nil, Unstored: nil, Profiles: nil,
	}
	setRunnerForges(&config, svc)
	if storeErr := setRunnerUnstored(&config, svc, cfg); storeErr != nil {
		return nil, storeErr
	}
	if readErr := setStepReaders(&config, cfg, svc); readErr != nil {
		return nil, readErr
	}

	handler, err := runnerapi.NewHandler(config)
	if err != nil {
		return nil, fmt.Errorf("runner api: %w", err)
	}

	return handler, nil
}

// sessionDeps are what the paths of a job session need: the recorder of the
// steps and the logs, the plan parts, and the issuer of the job tokens. A part
// that the server lacks is nil.
type sessionDeps struct {
	recorder job.CheckedRecorder
	plans    planDeps
	issuer   jobTokenIssuer
}

// sessionDepsOf returns the parts of the job session paths. The recorder is
// the one of WithJobRecorder, else the one that the server builds itself.
func sessionDepsOf(cfg *settings, svc services, applyGate job.ApplyClaimGate) (sessionDeps, error) {
	var deps sessionDeps

	err := deps.setRecorder(cfg, svc, applyGate)
	if err != nil {
		return deps, err
	}

	if deps.plans, err = planDepsOf(deps.recorder, svc, cfg); err != nil {
		return deps, err
	}

	if deps.issuer, err = jobTokenIssuerOf(cfg); err != nil {
		return deps, err
	}

	return deps, nil
}

// setRecorder sets the recorder of WithJobRecorder, else the one that the server
// builds itself. It sets none when the server lacks a part of it.
func (d *sessionDeps) setRecorder(cfg *settings, svc services, applyGate job.ApplyClaimGate) error {
	d.recorder = cfg.jobRecorder
	if d.recorder != nil {
		return nil
	}

	built, ok, err := newDurableRecorder(&jobRecorderInputs{
		jobs: cfg.jobStore, blobs: cfg.blobStore, updates: cfg.updateStore, namespaceStore: cfg.namespaceStore,
		wrapper: cfg.secretWrapper, now: cfg.now, namespaces: svc.namespaces, logger: cfg.logger,
		retention: cfg.jobRetention, gate: applyGate,
	})
	if err != nil {
		return err
	}

	if ok {
		d.recorder = built
	}

	return nil
}

// jobTokenIssuer is what the credentials path of a job session needs: the
// service that issues job tokens and the records of the principals that
// start jobs. Both are nil when the server issues no job tokens.
type jobTokenIssuer struct {
	tokens   *jobtoken.Service
	starters runnerapi.StarterRecords
}

// errNoStarterRecords is the error of a server that issues job tokens and
// keeps no records of principals.
var errNoStarterRecords = errors.New("the namespace store keeps no principals, which the job token issuer needs")

// errClaimerCannotBlock is the error of a server that keeps apply claims and
// runs jobs with a claimer that cannot block the job of a refused claim.
var errClaimerCannotBlock = errors.New("the job claimer cannot block the job of a refused claim")

// errClaimerNoApplyGate is the error of a server that runs jobs with a claimer
// that cannot take the apply gate of the job layer.
var errClaimerNoApplyGate = errors.New(
	"the job claimer cannot take the apply gate, so it cannot check the claim of an apply",
)

// errStoreNoStarterClasses is the error of a server that runs jobs with a
// namespace store that cannot read the classification of a starter.
var errStoreNoStarterClasses = errors.New(
	"the namespace store cannot read the classification of the starter of a job: " +
		"add the method IsClassified to the namespace store",
)

// errClaimerNoStarterClasses is the error of a server that runs jobs with a
// claimer that cannot take the reader of the classifications.
var errClaimerNoStarterClasses = errors.New(
	"the job claimer cannot check the classification of the starter of a job: use the claimer of job.NewClaimer",
)

// errNoRemainingResources is the error of a server that runs jobs and cannot count the
// resources that a destroy left.
var errNoRemainingResources = errors.New("the server cannot count the resources that a destroy job leaves")

// errClaimerNoDenialAudit is the error of a server whose namespace store has no
// audit log for the denied applies of the job layer.
var errClaimerNoDenialAudit = errors.New("the namespace store has no audit log for the denied applies of a job")

// jobTokenIssuerOf returns the issuer of the credentials path. A server with
// no job token store issues no job tokens, and the path answers not-found. A
// server with a job token store and no records of principals does not start:
// the issuer must name the record of the starter of each job.
func jobTokenIssuerOf(cfg *settings) (jobTokenIssuer, error) {
	if cfg.jobTokenStore == nil {
		return jobTokenIssuer{tokens: nil, starters: nil}, nil
	}

	records, ok := cfg.namespaceStore.(principal.Store)
	if !ok {
		return jobTokenIssuer{tokens: nil, starters: nil}, fmt.Errorf("%w: %w", ErrMissingOption, errNoStarterRecords)
	}

	return jobTokenIssuer{tokens: jobtoken.NewService(cfg.jobTokenStore, cfg.now), starters: records}, nil
}

// newRunnerPoolsHandler builds the runner management API. It returns false
// when the server has no runner stores or no public URL, as the protocol does.
func newRunnerPoolsHandler(
	cfg *settings, svc services, onFailure func(), proxies *proxysessionsvc.Service,
) (http.Handler, bool, error) {
	neutralAudit, err := auditStoreOf(cfg)
	if err != nil {
		return nil, false, err
	}

	publicURL := strings.TrimRight(strings.TrimSpace(cfg.publicURL), "/")
	if cfg.runners == nil || publicURL == "" {
		return nil, false, nil
	}

	idem, err := idempotencyMiddleware(cfg)
	if err != nil {
		return nil, false, err
	}

	pools, err := runnerpools.NewHandler(runnerpools.Config{
		Idempotency: idem,
		AddressGate: routeAddressGate(cfg),
		Namespaces:  svc.namespaces, Pools: cfg.runners, Members: cfg.runners,
		Authenticator: cfg.authenticator, Authorizer: cfg.authorizer,
		Audit: neutralAudit, OnAuditFailure: onFailure, DenialLimiter: cfg.denialLimiter,
		Sessions: cfg.sessionCookies, Logger: cfg.logger, ServerURL: publicURL, Now: cfg.now, Proxies: proxies,
	})
	if err != nil {
		return nil, false, fmt.Errorf("runner pools api: %w", err)
	}

	return pools, true, nil
}

// planDeps are what the plan paths of a launcher need. A part that the server
// lacks is nil, and the plan paths then answer not-found.
type planDeps struct {
	plans     job.PlanRecorder
	artifacts job.ArtifactReader
}

// planDepsOf returns the recorder as a plan recorder, and the reader of stored
// plans. A recorder from WithJobRecorder may not store plans, and a server may
// lack the stores for the reader.
func planDepsOf(recorder job.CheckedRecorder, svc services, cfg *settings) (planDeps, error) {
	var deps planDeps

	if p, ok := recorder.(job.PlanRecorder); ok {
		deps.plans = p
	}

	reader, canRead, err := newJobArtifactReader(svc, cfg)
	if err != nil {
		return planDeps{plans: nil, artifacts: nil}, err
	}

	if canRead {
		deps.artifacts = reader
	}

	return deps, nil
}

// jobRecorderInputs are the values that newDurableRecorder reads.
type jobRecorderInputs struct {
	jobs           job.Store
	blobs          blob.Store
	updates        stack.UpdateStore
	namespaceStore namespace.Store
	wrapper        secret.Wrapper
	now            func() time.Time
	logger         *slog.Logger
	namespaces     *namespace.Service
	// retention is the period of each new plan and each new job log version.
	retention jobRetention
	// gate denies an apply write without an accepted claim.
	gate job.ApplyClaimGate
}

// newDurableRecorder returns the recorder that the steps and the log chunks of
// a launcher call, for a server with no recorder from WithJobRecorder. It
// builds the durable recorder over the record store of the job store, the
// blob store and the item key sealer. It returns false when the server lacks
// one of these, so the step and log paths of a job session answer not-found
// and no launcher writes a byte. A job store that keeps jobs but cannot record
// is not an error: the server then serves no steps and no logs.
func newDurableRecorder(in *jobRecorderInputs) (*job.DurableRecorder, bool, error) {
	records, ok := in.jobs.(job.RecordStore)
	if !ok || in.blobs == nil || in.namespaces == nil || in.updates == nil || in.namespaceStore == nil {
		return nil, false, nil
	}

	refusals, err := blobRefusalsOf(in.namespaceStore, job.ArtifactBlobFamily(), in.now)
	if err != nil {
		return nil, false, err
	}

	blobs, err := job.NewArtifactBlobs(in.blobs, refusals)
	if err != nil {
		return nil, false, fmt.Errorf("job recorder blobs: %w", err)
	}

	sealer, err := newItemSealerOf(&itemSealerInputs{
		updates: in.updates, blobs: in.blobs, namespaces: in.namespaceStore, wrapper: in.wrapper, now: in.now,
	})
	if err != nil {
		return nil, false, fmt.Errorf("job recorder: %w", err)
	}

	// The server refuses a namespace store with no audit log at start, so this
	// is an error, not a skip: a denied apply always has its entry.
	denials, ok := in.namespaceStore.(job.DenialAuditor)
	if !ok {
		return nil, false, fmt.Errorf("job recorder: %w", errClaimerNoDenialAudit)
	}

	recorder, err := job.NewRecorder(job.RecorderConfig{
		Store: records, Jobs: in.jobs, Blobs: blobs, Sealer: sealer,
		Namespaces: jobNamespaces{namespaces: in.namespaces}, Retention: in.retention,
		ApplyGate: in.gate, DenialAudit: denials, Now: in.now, Log: in.logger,
	})
	if err != nil {
		return nil, false, fmt.Errorf("job recorder: %w", err)
	}

	return recorder, true, nil
}

// runnerHandlers holds the two runner handlers: the runner protocol and the
// management API of pools, join tokens and runners. Each is nil when the
// server has no runner stores or no public URL.
type runnerHandlers struct {
	protocol http.Handler
	pools    http.Handler
}

// newRunnerHandlers builds the runner protocol and the management API. Both
// share one proxy session service: the protocol serves the proxy session,
// and the management API serves the proxy settings of a pool.
func newRunnerHandlers(cfg *settings, svc services, onFailure func()) (runnerHandlers, error) {
	proxies, _, err := newProxySessionService(cfg, svc)
	if err != nil {
		return runnerHandlers{protocol: nil, pools: nil}, err
	}

	protocol, err := newRunnerHandler(cfg, svc, onFailure, proxies)
	if err != nil {
		return runnerHandlers{protocol: nil, pools: nil}, err
	}

	pools, _, err := newRunnerPoolsHandler(cfg, svc, onFailure, proxies)
	if err != nil {
		return runnerHandlers{protocol: nil, pools: nil}, err
	}

	return runnerHandlers{protocol: protocol, pools: pools}, nil
}

// newProxySessionService builds the service of the proxy session and of the
// proxy settings of a pool. The second result is false when the server lacks
// a store that the service reads: the runner stores, the proxy rule sets, the
// secret service, the durable operations, the jobs or the inventory. Without
// the service, the paths of the job proxy answer not-found and the proxy
// settings routes are not mounted. Both SQL adapters keep all of them.
func newProxySessionService(cfg *settings, svc services) (*proxysessionsvc.Service, bool, error) {
	settingsStore, ok := cfg.runners.(runner.PoolProxyStore)
	rules, hasRules := cfg.namespaceStore.(proxyRuleStore)

	if !ok || !hasRules || svc.secrets == nil || svc.namespaces == nil || cfg.durableStore == nil ||
		cfg.jobStore == nil || cfg.inventoryReader == nil {
		return nil, false, nil
	}

	entries, err := auditStoreOf(cfg)
	if err != nil {
		return nil, false, err
	}

	proxies, err := proxysessionsvc.New(proxysessionsvc.Config{
		Settings: settingsStore, Rules: rules.ProxyRules(), Secrets: svc.secrets, Namespaces: svc.namespaces,
		Operations: cfg.durableStore, Claims: cfg.runners, Jobs: cfg.jobStore, Runners: cfg.runners,
		Units: cfg.inventoryReader, Audit: entries, Logger: cfg.logger, Now: cfg.now,
	})
	if err != nil {
		return nil, false, fmt.Errorf("proxy session service: %w", err)
	}

	return proxies, true, nil
}

func runnerRelease(raw string) runner.Release {
	release, err := runner.ParseRelease(raw)
	if err != nil {
		// A development build has no release. It accepts only runners of the
		// release 0.0.x.
		return runner.Release{Major: 0, Minor: 0, Patch: 0, Pre: ""}
	}

	return release
}

func setRunnerForges(config *runnerapi.Config, svc services) {
	if svc.forgeSvc != nil {
		config.Forges = svc.forgeSvc
	}
}

func setRunnerUnstored(config *runnerapi.Config, svc services, cfg *settings) error {
	store, ok, err := newUnstoredStore(svc, cfg)
	if err != nil || !ok {
		return err
	}
	config.Unstored = store

	return nil
}
