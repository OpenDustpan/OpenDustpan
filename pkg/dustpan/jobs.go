package dustpan

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"

	jobsapi "opendustpan.org/opendustpan/internal/api/jobs"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/internal/plansummary"
	"opendustpan.org/opendustpan/internal/pulumiplan"
	"opendustpan.org/opendustpan/internal/tofuplan"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/jobtoken"
	"opendustpan.org/opendustpan/pkg/runner"
	"opendustpan.org/opendustpan/pkg/secret"
)

// WithJobStore sets the store of jobs. With it, the server serves the jobs
// API under /api/dustpan/v1/namespaces/{namespace}/jobs. Without it, the
// server serves no job route. With the runner stores (WithRunners), the
// inventory reader and a store of gates, the server also starts plan jobs
// through POST on that path.
func WithJobStore(st job.Store) Option {
	return func(o *settings) { o.jobStore = st }
}

// WithJobTokenStore sets the store of the job tokens that the server issues to
// the runner sessions of a job. With it, the authenticator chain resolves a
// job token behind a failure budget of its own, and the authorizer chain
// bounds every action of the principal to the unit of its job, so a runner
// session reaches the unit of its job only. Without it, the server issues no
// job token and resolves none. It needs the job store too (WithJobStore),
// because the rule of a job token reads the unit of the job on every request.
func WithJobTokenStore(st jobtoken.Store) Option {
	return func(o *settings) { o.jobTokenStore = st }
}

// addOptionalPorts sets the reader of the decision records, the middleware of the
// Idempotency-Key header, the viewer of the edits, the store of the freezes and the
// reader of the logs. A port that the server does not have stays a nil interface: a
// typed nil would pass the nil check of the handler and panic at the first call.
func addOptionalPorts(config *jobsapi.Config, svc services, cfg *settings) error {
	if store, ok := cfg.namespaceStore.(gate.Store); ok {
		config.Decisions = store.Records()
	}

	idem, err := idempotencyMiddleware(cfg)
	if err != nil {
		return err
	}

	config.Idempotency = idem

	viewer, canView, err := newEditViewer(svc, cfg)
	if err != nil {
		return err
	}

	if canView {
		config.Edits = viewer
	}

	if freezes, ok := cfg.jobStore.(job.FreezeStore); ok {
		config.Freezes = freezes
	}

	artifacts, canRead, err := newJobArtifactReader(svc, cfg)
	if err != nil {
		return err
	}

	if canRead {
		config.Artifacts = artifacts
	}

	return nil
}

// newJobsHandler builds the jobs API, or returns nil when no job store is
// set. starter is the job service, or nil when the server lacks a port that it needs.
func newJobsHandler(svc services, cfg *settings, onFailure func(), starter job.Starter) (http.Handler, error) {
	if cfg.jobStore == nil {
		return nil, nil //nolint:nilnil // No jobs API: no job store is set.
	}

	// The settings always hold the stream signal. defaultSettings creates it, and
	// the readiness probe sets it in drain. The jobs API reads the same signal,
	// so the handler makes no signal of its own.

	// A namespace store that keeps no audit entries is an error: a refusal
	// always writes its entry.
	neutralAudit, err := auditStoreOf(cfg)
	if err != nil {
		return nil, err
	}

	readers := jobPoolReadersOf(cfg)
	unstoredDeps, err := newJobsUnstoredDeps(svc, cfg)
	if err != nil {
		return nil, err
	}

	config := jobsapi.Config{
		Edits:         nil,
		Decisions:     nil,
		Idempotency:   nil,
		AddressGate:   routeAddressGate(cfg),
		Namespaces:    svc.namespaces,
		Jobs:          cfg.jobStore,
		Units:         cfg.inventoryReader,
		Artifacts:     nil,
		PlanReaders:   planReaders(),
		PlanRevealers: []plansummary.PlanRevealer{tofuplan.SummaryRevealer{}, pulumiplan.SummaryRevealer{}},
		Logs: &jobsapi.LogOptions{
			Poll: 0, MaxLife: 0, WriteTimeout: 0, PerPrincipal: 0, Total: 0,
			Stopping: cfg.streamStop.isStopping,
		},
		Cursors:           cfg.secretWrapper,
		Approvers:         jobApprovers(cfg),
		Starter:           starter,
		Principals:        NewJobApprovalReaders(principalStoreOf(cfg)).Principals,
		Freezes:           nil,
		Now:               cfg.now,
		Workers:           cfg.watch,
		Pools:             readers.pools,
		Runners:           readers.members,
		Authenticator:     cfg.authenticator,
		Authorizer:        cfg.authorizer,
		Audit:             neutralAudit,
		OnAuditFailure:    onFailure,
		DenialLimiter:     cfg.denialLimiter,
		Sessions:          cfg.sessionCookies,
		Logger:            cfg.logger,
		FreshPolicy:       freshPolicyOf(cfg),
		Unstored:          unstoredDeps.service,
		UnstoredInstaller: unstoredDeps.installer,
		LastDurable:       unstoredDeps.lastDurable,
		StateGuard:        unstoredDeps.stateGuard,
	}

	err = addOptionalPorts(&config, svc, cfg)
	if err != nil {
		return nil, err
	}

	handler, err := jobsapi.NewHandler(config)
	if err != nil {
		return nil, fmt.Errorf("jobs api: %w", err)
	}

	return handler, nil
}

// newJobArtifactReader builds the reader of job logs over the record store of
// the job store, the blob store and the item key sealer. It returns nil when
// the server lacks one of them (false): the server then serves no log route.
func newJobArtifactReader(svc services, cfg *settings) (*job.ArtifactReads, bool, error) {
	p, ok, err := newJobArtifactParts(svc, cfg)
	if err != nil || !ok {
		return nil, false, err
	}

	reader, err := job.NewArtifactReader(p.records, p.blobs, p.sealer, jobNamespaces{namespaces: svc.namespaces})
	if err != nil {
		return nil, false, fmt.Errorf("job log reader: %w", err)
	}

	return reader, true, nil
}

// jobArtifactParts are the ports that the reader and the store of job logs
// share.
type jobArtifactParts struct {
	records job.RecordStore
	blobs   *job.ArtifactBlobs
	sealer  *secret.ItemKeySealer
}

// newJobArtifactParts builds the ports of the reader and the store of job logs:
// the record store of the job store, the artifact blobs and the item key
// sealer. It returns false when the server lacks one of them.
func newJobArtifactParts(svc services, cfg *settings) (jobArtifactParts, bool, error) {
	records, ok := cfg.jobStore.(job.RecordStore)
	if !ok || cfg.blobStore == nil || svc.namespaces == nil || cfg.updateStore == nil || cfg.namespaceStore == nil {
		return jobArtifactParts{records: nil, blobs: nil, sealer: nil}, false, nil
	}

	refusals, err := blobRefusalsOf(cfg.namespaceStore, job.ArtifactBlobFamily(), cfg.now)
	if err != nil {
		return jobArtifactParts{records: nil, blobs: nil, sealer: nil}, false, err
	}

	blobs, err := job.NewArtifactBlobs(cfg.blobStore, refusals)
	if err != nil {
		return jobArtifactParts{records: nil, blobs: nil, sealer: nil}, false, fmt.Errorf("job log blobs: %w", err)
	}

	sealer, err := newItemSealerOf(&itemSealerInputs{
		updates: cfg.updateStore, blobs: cfg.blobStore, namespaces: cfg.namespaceStore,
		wrapper: cfg.secretWrapper, now: cfg.now,
	})
	if err != nil {
		return jobArtifactParts{records: nil, blobs: nil, sealer: nil}, false, fmt.Errorf("job log reader: %w", err)
	}

	return jobArtifactParts{records: records, blobs: blobs, sealer: sealer}, true, nil
}

// newJobArtifactStore builds the store of job logs that redacts a log, over the
// ports of the reader and the redaction store of the job store. It returns nil
// when the server lacks one of them (false): the service then answers that it
// cannot redact a log, and the server keeps no half-built store.
func newJobArtifactStore(svc services, cfg *settings) (*job.ArtifactStores, bool, error) {
	redactions, ok := cfg.jobStore.(job.RedactionStore)
	if !ok {
		return nil, false, nil
	}

	p, ok, err := newJobArtifactParts(svc, cfg)
	if err != nil || !ok {
		return nil, false, err
	}

	store, err := job.NewArtifactStore(job.ArtifactStoreConfig{
		Records: p.records, Redactions: redactions, Jobs: cfg.jobStore, Blobs: p.blobs, Sealer: p.sealer,
		Namespaces: jobNamespaces{namespaces: svc.namespaces}, Now: cfg.now,
	})
	if err != nil {
		return nil, false, fmt.Errorf("job log store: %w", err)
	}

	return store, true, nil
}

// FlushError sends the data written so far to the client, so a stream, such as a
// job log, reaches it before the handler ends. A flush before any header
// records the status 200 that the server then sends, so the status stays
// correct in the metrics and the log.
func (w *statusWriter) FlushError() error {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}

	if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil {
		return fmt.Errorf("flush: %w", err)
	}

	return nil
}

// Unwrap returns the writer below, so that http.ResponseController reaches its
// deadlines. Without it, a deadline that a handler sets has no effect.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// pollStop tells the waiting polls of the runner protocol that the HTTP server
// shuts down. It comes after the drain, not at its start: a runner polls again
// at once after an answer, and this instance still serves in the drain.
type pollStop struct {
	once sync.Once
	ch   chan struct{}
}

func newPollStop() *pollStop {
	return &pollStop{once: sync.Once{}, ch: make(chan struct{})}
}

// stop sets the signal. A second call does nothing.
func (p *pollStop) stop() { p.once.Do(func() { close(p.ch) }) }

// streamStop tells the log streams of the jobs API that the process stops.
type streamStop struct{ stopped atomic.Bool }

// stop sets the signal. A nil signal ignores it.
func (s *streamStop) stop() {
	if s != nil {
		s.stopped.Store(true)
	}
}

// isStopping reports whether the process stops.
func (s *streamStop) isStopping() bool { return s != nil && s.stopped.Load() }

type jobReaders struct {
	pools   runner.PoolReader
	members runner.MemberLister
}

func jobPoolReadersOf(cfg *settings) jobReaders {
	// A nil runner store must stay a nil interface: a typed nil would pass the
	// nil check of the handler and panic at the first read.
	if cfg.runners == nil {
		return jobReaders{pools: nil, members: nil}
	}

	return jobReaders{pools: cfg.runners, members: cfg.runners}
}

type jobsUnstoredDeps struct {
	service     jobsapi.UnstoredService
	installer   jobsapi.UnstoredInstaller
	lastDurable jobsapi.LastDurableReader
	stateGuard  stategate.Guard
}

func newJobsUnstoredDeps(svc services, cfg *settings) (jobsUnstoredDeps, error) {
	var out jobsUnstoredDeps
	store, ok, err := newUnstoredStore(svc, cfg)
	if err != nil {
		return out, err
	}
	if ok {
		out.service = store
		if svc.workspaces != nil {
			out.installer = svc.workspaces
			out.lastDurable = svc.workspaces
		}
		if svc.stateWrite.guard != nil {
			out.stateGuard = svc.stateWrite.guard
		}
	}
	if svc.workspaces != nil && out.lastDurable == nil {
		out.lastDurable = svc.workspaces
	}

	return out, nil
}
