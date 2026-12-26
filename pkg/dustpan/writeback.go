package dustpan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/writebacksvc"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// writeBackCleanupPurpose is the name of the housekeeping purpose of the
	// cleanup of write-back jobs.
	writeBackCleanupPurpose = "write-back-cleanup"
	// writeBackCleanupLoops is how many cleanups one instance runs at a time.
	// The second look of a cleanup waits up to two minutes, so one loop would
	// hold back the cleanup of the next job.
	writeBackCleanupLoops = 4
	// reviewCatchUpRetry is the wait before the server tries the catch-up reads again.
	reviewCatchUpRetry = 30 * time.Second
)

var errCleanerPorts = errors.New(
	"write-back cleanup: the namespace store has no audit log or no state of the installation",
)

// newWriteBackCleaner builds the cleanup of write-back jobs, the operation
// job.abandon. It returns false when the server lacks a port that the cleanup
// needs: the job store, the durable store, the namespace service, the Git host
// service or the authorizer. A namespace store without the state of the
// installation or without the audit log is an error: the job store starts the
// operations in any case, and nothing would run them.
func newWriteBackCleaner(svc services, cfg *settings) (*writebacksvc.Cleaner, bool, error) {
	if cfg.jobStore == nil || cfg.durableStore == nil || svc.namespaces == nil || svc.forgeSvc == nil ||
		cfg.authorizer == nil {
		return nil, false, nil
	}

	state, hasState := cfg.namespaceStore.(maintenance.Store)
	log, hasAudit := cfg.namespaceStore.(job.DenialAuditor)

	if !hasState || !hasAudit {
		return nil, false, errCleanerPorts
	}

	housekeeper, err := housekeepingPrincipalOf(writeBackCleanupPurpose)
	if err != nil {
		return nil, false, err
	}

	logger := cfg.logger
	if logger == nil {
		logger = slog.Default()
	}

	cleaner, err := writebacksvc.NewCleaner(writebacksvc.CleanerConfig{
		Jobs: cfg.jobStore, Namespaces: jobNamespaces{namespaces: svc.namespaces},
		OpenHost: func(
			ctx context.Context, e audit.Entry, ns namespace.Name, id string,
		) (writebacksvc.CleanupHost, error) {
			return svc.forgeSvc.Open(ctx, e, ns, id)
		},
		Principal: housekeeper, Authorizer: cfg.authorizer, Now: cfg.now, Wait: nil, Logger: logger,
		Ready: func(ctx context.Context) error { return takesWrites(ctx, state) }, Audit: log,
	})
	if err != nil {
		return nil, false, fmt.Errorf("write-back cleanup: %w", err)
	}

	return cleaner, true, nil
}

// newWriteBackReviews builds the reader of the review requests of write-back jobs,
// which also runs the operation job.review-watch. It returns false when the server
// lacks a port that newWriteBackCleaner needs too.
func newWriteBackReviews(svc services, cfg *settings) (*writebacksvc.Reviews, bool, error) {
	if cfg.jobStore == nil || cfg.durableStore == nil || svc.namespaces == nil || svc.forgeSvc == nil ||
		cfg.authorizer == nil {
		return nil, false, nil
	}

	state, hasState := cfg.namespaceStore.(maintenance.Store)
	log, hasAudit := cfg.namespaceStore.(job.DenialAuditor)

	if !hasState || !hasAudit {
		return nil, false, errCleanerPorts
	}

	// The watch changes a job as the reconcile does, so it is the same principal.
	reconciler, err := housekeepingPrincipalOf("job-reconcile")
	if err != nil {
		return nil, false, err
	}

	logger := cfg.logger
	if logger == nil {
		logger = slog.Default()
	}

	reviews, err := writebacksvc.NewReviews(writebacksvc.ReviewsConfig{
		Jobs: cfg.jobStore, Namespaces: jobNamespaces{namespaces: svc.namespaces},
		OpenHost: func(
			ctx context.Context, e audit.Entry, ns namespace.Name, id string,
		) (writebacksvc.ReviewHost, error) {
			return svc.forgeSvc.Open(ctx, e, ns, id)
		},
		Principal: reconciler, Authorizer: cfg.authorizer, Now: cfg.now, Logger: logger,
		Ready: func(ctx context.Context) error { return takesWrites(ctx, state) }, Audit: log,
	})
	if err != nil {
		return nil, false, fmt.Errorf("write-back reviews: %w", err)
	}

	return reviews, true, nil
}

// reviewReaderOf returns the function that reads a review request for the job service
// and the reconcile, or nil for a server with no reader.
func reviewReaderOf(
	svc services, cfg *settings,
) (func(ctx context.Context, j *job.Job) (job.Change, bool, error), error) {
	reviews, ok, err := newWriteBackReviews(svc, cfg)
	if err != nil || !ok || reviews == nil {
		return nil, err
	}

	return reviews.Read, nil
}

// takesWrites returns an error that wraps maintenance.ErrInMaintenance when the
// installation is not in the normal state. The store refuses each write in that
// state too. This check comes before the calls to the Git host, which the store
// cannot refuse.
func takesWrites(ctx context.Context, store maintenance.Store) error {
	state, err := store.GetState(ctx)
	if err != nil {
		return fmt.Errorf("read the installation state: %w", err)
	}

	if state != maintenance.StateNormal {
		return maintenance.ErrInMaintenance
	}

	return nil
}

// writeBackKinds returns the kinds that the runner of the cleanups claims.
func (s *Server) writeBackKinds() []durable.KindSpec {
	kinds := []durable.KindSpec{s.writeBackCleaner.Kind()}
	if s.writeBackReviews != nil {
		kinds = append(kinds, s.writeBackReviews.Kind())
	}

	if s.reviewEnded != nil {
		kinds = append(kinds, s.reviewEnded.Kind())
	}

	return kinds
}

// newWriteBackRunner builds the runner that claims the cleanups. It is not the
// runner of the job schedules, because a slow Git host must not hold back a
// schedule.
func (s *Server) newWriteBackRunner() (*durable.Runner, error) {
	runner, err := durable.NewRunner(durable.RunnerConfig{
		Store:                s.tracked(),
		Owner:                s.durableOwner,
		Kinds:                s.writeBackKinds(),
		Lease:                s.leaseSetting(),
		RenewEvery:           0,
		PollEvery:            0,
		MaxAttempts:          writebacksvc.CleanupAttempts,
		ExpiryLimit:          0,
		DeadlineReleaseLimit: 0,
		Backoff:              durable.Backoff{Base: writebacksvc.CleanupBackoff, Max: writebacksvc.CleanupMaxBackoff},
		ClaimBackoff:         durable.Backoff{Base: 0, Max: 0},
		WriteTimeout:         0,
		// Maintenance mode refuses the record of a result. The operation waits,
		// and the wait counts no attempt.
		Deferred:           func(err error) bool { return errors.Is(err, maintenance.ErrInMaintenance) },
		StopOnRenewalError: true,
		Logger:             s.logger,
		Rand:               nil,
	})
	if err != nil {
		return nil, fmt.Errorf("write-back runner: %w", err)
	}

	return runner, nil
}

// startWriteBack starts the loops of the write-back executor and of its cleanup
// on ctx. A server without one of them starts no loop for it.
func (s *Server) startWriteBack(ctx context.Context, sweeps *sync.WaitGroup) error {
	if s.writeBackExecutor != nil {
		for range writeBackLoops {
			sweeps.Go(func() { s.writeBackExecutor.Run(ctx) })
		}
	}

	if s.writeBackCleaner == nil {
		return nil
	}

	runner, err := s.newWriteBackRunner()
	if err != nil {
		return err
	}

	for range writeBackCleanupLoops {
		sweeps.Go(func() { runner.Run(ctx) })
	}

	if s.writeBackReviews != nil {
		sweeps.Go(func() { s.catchUpReviews(ctx) })
	}

	return nil
}

// catchUpReviews starts one read of each review request that a job waits for, for the
// events that did not arrive while the server was down. It tries again until it works,
// for example after a maintenance.
func (s *Server) catchUpReviews(ctx context.Context) {
	ticker := time.NewTicker(reviewCatchUpRetry)
	defer ticker.Stop()

	for {
		err := s.writeBackReviews.CatchUp(ctx, s.tracked())
		if err == nil || ctx.Err() != nil {
			return
		}

		s.logger.WarnContext(ctx, "the server could not start the reads of the review requests",
			slog.String("error_class", durable.ErrorClass(err)))

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
