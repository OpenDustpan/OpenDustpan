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
	// writeBackCleanupBackoff is the delay before the first retry.
	writeBackCleanupBackoff = 5 * time.Second
)

// newWriteBackCleaner builds the cleanup of write-back jobs, the operation
// job.abandon. It returns false when the server lacks a port that the cleanup
// needs: the job store, the durable store, the namespace service, the Git host
// service or the authorizer.
func newWriteBackCleaner(svc services, cfg *settings) (*writebacksvc.Cleaner, bool, error) {
	if cfg.jobStore == nil || cfg.durableStore == nil || svc.namespaces == nil || svc.forgeSvc == nil ||
		cfg.authorizer == nil {
		return nil, false, nil
	}

	housekeeper, err := housekeepingPrincipalOf(writeBackCleanupPurpose)
	if err != nil {
		return nil, false, err
	}

	log := cfg.logger
	if log == nil {
		log = slog.Default()
	}

	cleaner, err := writebacksvc.NewCleaner(writebacksvc.CleanerConfig{
		Jobs: cfg.jobStore, Namespaces: jobNamespaces{namespaces: svc.namespaces},
		OpenHost: func(
			ctx context.Context, e audit.Entry, ns namespace.Name, id string,
		) (writebacksvc.CleanupHost, error) {
			return svc.forgeSvc.Open(ctx, e, ns, id)
		},
		Principal: housekeeper, Authorizer: cfg.authorizer, Now: cfg.now, Wait: nil, Logger: log,
	})
	if err != nil {
		return nil, false, fmt.Errorf("write-back cleanup: %w", err)
	}

	return cleaner, true, nil
}

// newWriteBackRunner builds the runner that claims the cleanups. It is not the
// runner of the job schedules, because a slow Git host must not hold back a
// schedule.
func (s *Server) newWriteBackRunner() (*durable.Runner, error) {
	runner, err := durable.NewRunner(durable.RunnerConfig{
		Store:                s.tracked(),
		Owner:                s.durableOwner,
		Kinds:                []durable.KindSpec{s.writeBackCleaner.Kind()},
		Lease:                s.leaseSetting(),
		RenewEvery:           0,
		PollEvery:            0,
		MaxAttempts:          writebacksvc.CleanupAttempts,
		ExpiryLimit:          0,
		DeadlineReleaseLimit: 0,
		Backoff:              durable.Backoff{Base: writeBackCleanupBackoff, Max: writebacksvc.CleanupMaxBackoff},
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

// startWriteBack starts the loops of the cleanup on ctx, or nothing when the
// server has none.
func (s *Server) startWriteBack(ctx context.Context, sweeps *sync.WaitGroup) error {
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

	return nil
}
