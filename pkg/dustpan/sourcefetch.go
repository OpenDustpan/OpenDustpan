package dustpan

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/api/runnerapi"
	"opendustpan.org/opendustpan/internal/gitfetch"
	"opendustpan.org/opendustpan/internal/metrics"
	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/sourcesvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/egress"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// sourceFetches is the number of source.fetch operations that one worker runs at the
// same time. A large pack can take many minutes, so a fetch does not stop the job
// schedules, and does not wait for the one before it while a runner is free.
const sourceFetches = 4

// sourceSnapshotSettings holds the store of the source snapshots, or nil.
type sourceSnapshotSettings struct{ store source.Store }

// sourceFetchRunners are the runners of the operation source.fetch of one worker.
type sourceFetchRunners []*durable.Runner

// withSourceSnapshots sets the store of the source snapshots: the code that the server
// gets from a Git host for the runner jobs. The worker gets the code only when this
// store, the Git host store, the issuer store, the job store, the durable store, the
// blob store and the secret key store are set.
func withSourceSnapshots(st source.Store) Option {
	return func(o *settings) { o.sourceSnapshots.store = st }
}

// newSourceFetchRunners returns the runners of the operation source.fetch. It returns
// none when the server lacks a port that the operation needs.
func newSourceFetchRunners(
	cfg *settings, svc services, observed *metrics.ServerMetrics,
) (sourceFetchRunners, error) {
	if cfg.sourceSnapshots.store == nil {
		return nil, nil
	}

	entries, hasAudit := cfg.namespaceStore.(audit.Store)
	modes, hasModes := cfg.namespaceStore.(maintenance.Store)

	if !hasAudit || !hasModes || !fetchesSource(cfg, svc) {
		cfg.logger.Warn("this server does not get the code of the jobs: a store that the fetch needs is not set")

		return nil, nil
	}

	fetch, err := newSourceFetch(cfg, svc, entries, modes, observed)
	if err != nil {
		return nil, err
	}

	runners := make(sourceFetchRunners, 0, sourceFetches)

	for range sourceFetches {
		runner, err := durable.NewRunner(sourceRunnerConfig(cfg, fetch.Kind(durable.DefaultMaxAttempts)))
		if err != nil {
			return nil, fmt.Errorf("source fetch runner: %w", err)
		}

		runners = append(runners, runner)
	}

	return runners, nil
}

// sourceRunnerConfig returns the configuration of one runner of the operation kind.
func sourceRunnerConfig(cfg *settings, kind durable.KindSpec) durable.RunnerConfig {
	var ops durable.Store = cfg.durableStore
	if cfg.watch != nil {
		ops = trackingOps{Store: ops, watch: cfg.watch}
	}

	return durable.RunnerConfig{
		Store:                ops,
		Owner:                durableOwner(cfg),
		Kinds:                []durable.KindSpec{kind},
		Lease:                cfg.operationLease,
		RenewEvery:           0,
		PollEvery:            0,
		MaxAttempts:          durable.DefaultMaxAttempts,
		ExpiryLimit:          0,
		DeadlineReleaseLimit: 0,
		Backoff:              durable.Backoff{Base: 0, Max: 0},
		ClaimBackoff:         durable.Backoff{Base: 0, Max: 0},
		WriteTimeout:         0,
		// Maintenance mode refuses the write of the snapshot. The fetch waits,
		// and the wait counts no attempt.
		Deferred:           func(err error) bool { return errors.Is(err, maintenance.ErrInMaintenance) },
		StopOnRenewalError: false,
		Logger:             cfg.logger,
		Rand:               nil,
	}
}

// fetchesSource reports whether the server has each store that a fetch needs. The
// start of a job asks it too, so that no job waits for a fetch that no worker runs.
func fetchesSource(cfg *settings, svc services) bool {
	_, hasAudit := cfg.namespaceStore.(audit.Store)
	_, hasModes := cfg.namespaceStore.(maintenance.Store)

	return hasAudit && hasModes && cfg.sourceSnapshots.store != nil && svc.forgeSvc != nil &&
		cfg.issuerStore != nil && cfg.jobStore != nil && cfg.durableStore != nil && cfg.blobStore != nil && svc.secrets != nil
}

// newSourceFetch returns the operation source.fetch. Its connections have the address
// rules, the TLS policy and the root certificates of the Git host connections.
func newSourceFetch(
	cfg *settings, svc services, entries audit.Store, modes maintenance.Store, observed *metrics.ServerMetrics,
) (*sourcesvc.Fetch, error) {
	blobs, err := newSourceBlobs(cfg, svc)
	if err != nil {
		return nil, err
	}

	rules, err := gitHostRules(cfg)
	if err != nil {
		return nil, err
	}

	git, err := gitfetch.New(sourceGitConfig(cfg, svc, rules, entries, observed))
	if err != nil {
		return nil, fmt.Errorf("source git client: %w", err)
	}

	getter := sourceGetter{jobs: cfg.jobStore, modes: modes, git: git, now: cfg.now}

	fetch, err := sourcesvc.NewFetch(sourcesvc.Config{
		Store:      cfg.sourceSnapshots.store,
		Namespaces: cfg.issuerStore,
		Blobs:      blobs,
		Getter: func(ctx context.Context, in source.FetchInput) (sourcesvc.Getter, error) {
			return getter.of(ctx, in)
		},
		Logger:  cfg.logger,
		Timeout: 0,
	})
	if err != nil {
		return nil, fmt.Errorf("source fetch: %w", err)
	}

	return fetch, nil
}

// sourceGitConfig returns the configuration of the git client of the fetches.
func sourceGitConfig(
	cfg *settings, svc services, rules egress.Rules, entries audit.Store, observed *metrics.ServerMetrics,
) gitfetch.Config {
	return gitfetch.Config{
		Connections: svc.forgeSvc,
		Namespaces:  jobNamespaces{namespaces: svc.namespaces},
		Audit:       entries,
		Rules:       rules,
		TLS:         cfg.tlsPolicy,
		RootCAs:     cfg.gitHost.cas,
		Resolver:    nil,
		Timeout:     0,
		IdleTimeout: 0,
		MaxPack:     0,
		Now:         cfg.now,
		AuditLost:   func() { observed.IncAuditAppendFailure() },
		Logger:      cfg.logger,
	}
}

// sourceGetter makes the Git client of one fetch.
type sourceGetter struct {
	jobs  jobClaimReader
	modes maintenance.Store
	git   *gitfetch.Adapter
	now   func() time.Time
}

// of returns the Git client for the fetch of in. The audit entry of a refused address
// names the job, and the person or the principal that started it. The job names the agent,
// if one started it.
func (g sourceGetter) of(ctx context.Context, in source.FetchInput) (*gitfetch.Fetcher, error) {
	// Maintenance mode refuses the record of the pack at the end. This check comes
	// first, so that a fetch that waits does not get the pack again and again.
	state, err := g.modes.GetState(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the installation state for a source fetch: %w", err)
	}

	if state != maintenance.StateNormal {
		return nil, fmt.Errorf("source fetch: %w", maintenance.ErrInMaintenance)
	}

	j, err := g.jobs.Get(ctx, job.ID(in.Job))
	if errors.Is(err, job.ErrNotFound) {
		return nil, fmt.Errorf("%w: the job of a source fetch does not exist", source.ErrFetchFailed)
	}

	if err != nil {
		return nil, fmt.Errorf("read the job of a source fetch: %w", err)
	}

	// Defense in depth: the start of a job writes the input in its own transaction.
	// This check stays so that an input with the job of another namespace cannot put
	// a principal of that namespace into an audit entry of this one.
	if j.NamespaceID != in.NamespaceID {
		return nil, fmt.Errorf("%w: the job of a source fetch is in another namespace", source.ErrFetchFailed)
	}

	return g.git.For(audit.Entry{
		At: g.now(), Namespace: "", Subject: j.StartedBy, IDPSubject: "", TokenID: "", Action: "", Object: "",
		Version: "", ValuePath: "", ValueCount: nil, Changes: nil, SourceIP: "", UserAgent: "",
		Channel: audit.ChannelAPI, Kind: audit.KindSecurity, Outcome: audit.OutcomeDenied, RequestID: "", ObjectID: "",
		PrevHash: "", Hash: "", Sequence: 0, FenceVersion: 0, PrincipalKind: "", JobID: in.Job, Reason: "", Origin: nil,
	}), nil
}

// startSourceFetches starts the runners of the operation source.fetch.
func (s *Server) startSourceFetches(ctx context.Context, sweeps *sync.WaitGroup) {
	for _, runner := range s.sourceFetches {
		sweeps.Go(func() { runner.Run(ctx) })
	}
}

// newSourceBlobs returns the sealed packs of the server.
func newSourceBlobs(cfg *settings, svc services) (*sourcesvc.Blobs, error) {
	refusals, err := blobRefusals(cfg, sourcesvc.BlobFamily())
	if err != nil {
		return nil, err
	}

	blobs, err := sourcesvc.NewBlobs(cfg.blobStore, svc.secrets, refusals)
	if err != nil {
		return nil, fmt.Errorf("source pack blobs: %w", err)
	}

	return blobs, nil
}

// setSourceReader gives the runner protocol the code of the jobs. A server that keeps no
// code has no reader. Then the source path of a job session answers with the reason.
func setSourceReader(to *runnerapi.Config, cfg *settings, svc services) error {
	if cfg.sourceSnapshots.store == nil || cfg.blobStore == nil || svc.secrets == nil {
		return nil
	}

	blobs, err := newSourceBlobs(cfg, svc)
	if err != nil {
		return err
	}

	reader, err := sourcesvc.NewReader(cfg.sourceSnapshots.store, blobs)
	if err != nil {
		return fmt.Errorf("source reader: %w", err)
	}

	to.Sources = reader

	return nil
}
