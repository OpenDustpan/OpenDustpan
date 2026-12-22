package dustpan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/source"
	"opendustpan.org/opendustpan/internal/sourcesvc"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/maintenance"
)

// errNoSourceSweep reports a store that lacks a port of the sweep.
var errNoSourceSweep = errors.New("the server cannot delete the old code of runner jobs")

// sourceSweepPorts are the ports of the store that the sweep needs.
type sourceSweepPorts struct {
	snapshots source.SweepStore
	guard     blobguard.Leases
	clock     blob.DatabaseClock
	entries   sourcesvc.SweepAudit
	modes     maintenance.Store
}

// sourceSweepPortsOf returns the ports, or errNoSourceSweep for a store that lacks one.
func sourceSweepPortsOf(cfg *settings) (sourceSweepPorts, error) {
	snapshots, hasSweep := cfg.sourceSnapshots.store.(source.SweepStore)
	guard, hasGuard := cfg.namespaceStore.(blobguard.Leases)
	clock, hasClock := cfg.namespaceStore.(blob.DatabaseClock)
	entries, hasAudit := cfg.namespaceStore.(sourcesvc.SweepAudit)

	modes, hasModes := cfg.namespaceStore.(maintenance.Store)

	ports := sourceSweepPorts{snapshots: snapshots, guard: guard, clock: clock, entries: entries, modes: modes}
	if !hasSweep || !hasGuard || !hasClock || !hasAudit || !hasModes {
		return ports, fmt.Errorf("%w: a port of the store is missing", errNoSourceSweep)
	}

	return ports, nil
}

// setSourceSweeper gives out the sweep of the old code of runner jobs. It gives none for a
// server that keeps no code. A server that keeps code and cannot delete it does not
// start: its blob store would grow with no end.
func (out *assembleWorkersOut) setSourceSweeper(cfg *settings, svc services) error {
	if cfg.sourceSnapshots.store == nil || cfg.blobStore == nil || svc.secrets == nil || cfg.durableStore == nil {
		return nil
	}

	ports, err := sourceSweepPortsOf(cfg)
	if err != nil {
		return err
	}

	who, err := housekeepingPrincipalOf("source-sweep")
	if err != nil {
		return err
	}

	blobs, err := newSourceBlobs(cfg, svc)
	if err != nil {
		return err
	}

	out.sourceSweeper, err = sourcesvc.NewSweeper(sourcesvc.SweepConfig{
		Store: ports.snapshots, Blobs: blobs, Namespaces: svc.namespaces, Modes: ports.modes, Guard: ports.guard,
		OnDeleteWait: blobDeleteWait(cfg.observed), Clock: ports.clock, Audit: ports.entries, Principal: who,
		Authorizer: cfg.authorizer, Logger: cfg.logger, Now: cfg.now, Limit: 0,
	})
	if err != nil {
		return fmt.Errorf("source sweep: %w", err)
	}

	return nil
}

// sourceSweepSchedule returns the schedule of the sweep of old code.
func (s *Server) sourceSweepSchedule() []durable.ScheduleSpec {
	if s.sourceSweeper == nil {
		return nil
	}

	return []durable.ScheduleSpec{{
		Name: sourcesvc.SweepName, Kind: sourcesvc.KindSweep, Version: sourcesvc.SweepVersion,
		Interval: sourcesvc.SweepInterval, Input: nil,
	}}
}

// sourceSweepKind returns the runner kind of the sweep of old code. The output of its
// step is the result of the run in JSON.
func (s *Server) sourceSweepKind() []durable.KindSpec {
	if s.sourceSweeper == nil {
		return nil
	}

	run := func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
		res, err := s.sourceSweeper.Sweep(ctx)
		if errors.Is(err, identity.ErrDenied) {
			// The next tick asks again. A retry would only write one more denied entry.
			return nil, durable.Permanent(err)
		}

		if err != nil {
			return nil, fmt.Errorf("source sweep: %w", err)
		}

		out, err := json.Marshal(res)
		if err != nil {
			return nil, fmt.Errorf("source sweep: encode the result: %w", err)
		}

		return out, nil
	}

	return []durable.KindSpec{{
		Kind: sourcesvc.KindSweep, Version: sourcesvc.SweepVersion, MinVersion: sourcesvc.SweepVersion,
		Steps: []durable.Step{{Name: jobStepName, Run: run}},
	}}
}
