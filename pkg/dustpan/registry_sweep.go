package dustpan

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/registry/sweep"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/principal"
)

// registrySweeper runs the sweep of the registry files that no release names.
type registrySweeper interface {
	Sweep(ctx context.Context, claim durable.Claim) (sweep.Result, error)
}

// configureRegistrySweep sets the registry sweep of the server. It sets none when
// the server has no registry. A server with a registry that lacks a port of the
// sweep logs a warning and deletes no registry file.
func (out *assembleWorkersOut) configureRegistrySweep(cfg *settings) error {
	if cfg.registry == nil || cfg.registry.releases == nil {
		return nil
	}

	guard, hasGuard := cfg.namespaceStore.(blobguard.Leases)
	clock, hasClock := cfg.namespaceStore.(blob.DatabaseClock)
	entries, hasEntries := cfg.namespaceStore.(audit.ServerStore)

	hasBlobs, hasDurable := cfg.blobStore != nil, cfg.durableStore != nil

	if !hasBlobs || !hasDurable || !hasGuard || !hasClock || !hasEntries || cfg.authorizer == nil {
		cfg.logger.Warn("the server deletes no registry file: it lacks a port of the registry sweep",
			slog.Bool("blob_store", hasBlobs), slog.Bool("durable_store", hasDurable),
			slog.Bool("delete_guard", hasGuard), slog.Bool("database_clock", hasClock),
			slog.Bool("installation_audit", hasEntries), slog.Bool("authorizer", cfg.authorizer != nil))

		return nil
	}

	purpose, ok := principal.HousekeepingPurposeNamed("registry-sweep")
	if !ok {
		return fmt.Errorf("registry sweep: %w", errNoJobHousekeepingPurpose)
	}

	refusals, err := blobRefusals(cfg, sweep.BlobFamily())
	if err != nil {
		return err
	}

	s, err := sweep.New(sweep.Config{
		Store: cfg.registry.releases, Blobs: cfg.blobStore, Namespaces: cfg.namespaceStore, Guard: guard,
		OnDeleteWait: blobDeleteWait(cfg.observed), Clock: clock, Refusals: refusals, Audit: entries,
		Principal: principal.Housekeeping(purpose), Authorizer: cfg.authorizer, Logger: cfg.logger, Now: cfg.now,
	})
	if err != nil {
		return fmt.Errorf("registry sweep: %w", err)
	}

	out.registry = s

	return nil
}

// registrySweepSchedule returns the schedule of the registry sweep.
func (s *Server) registrySweepSchedule() []durable.ScheduleSpec {
	if s.registrySweeper == nil {
		return nil
	}

	return []durable.ScheduleSpec{{
		Name: sweep.Name, Kind: sweep.Kind, Version: sweep.Version, Interval: sweep.Interval, Input: nil,
	}}
}

// registrySweepKind returns the runner kind of the registry sweep. The output
// of its step is the result of the run in JSON.
func (s *Server) registrySweepKind() []durable.KindSpec {
	if s.registrySweeper == nil {
		return nil
	}

	return []durable.KindSpec{{
		Kind: sweep.Kind, Version: sweep.Version, MinVersion: sweep.Version,
		Steps: []durable.Step{{Name: jobStepName, Run: s.registrySweepStep}}, EndStuck: nil,
	}}
}

// registrySweepStep runs the registry sweep once, under the claim of the step.
func (s *Server) registrySweepStep(ctx context.Context, step durable.StepContext) ([]byte, error) {
	res, err := s.registrySweeper.Sweep(ctx, step.Operation.Claim)
	if s.observed != nil {
		// Count deletions even when the run stopped early. A zero time
		// preserves the timestamp of the last completed run.
		var completed time.Time
		if err == nil && !res.Held && res.Skipped == "" {
			completed = s.now()
		}

		s.observed.ObserveRegistrySweep(res.Staged, res.Content, completed)
	}

	if err != nil {
		return nil, fmt.Errorf("registry sweep: %w", err)
	}

	s.logger.InfoContext(ctx, "registry sweep: deleted the files that no release names",
		slog.Int("staged", res.Staged), slog.Int("content", res.Content), slog.Int("in_use", res.InUse),
		slog.Int("unknown", res.Unknown), slog.Int("failed", res.Failed), slog.Bool("held", res.Held),
		slog.Bool("bounded", res.Bounded), slog.String("skipped", res.Skipped))

	out, err := json.Marshal(res)
	if err != nil {
		return nil, fmt.Errorf("registry sweep: encode the result: %w", err)
	}

	return out, nil
}
