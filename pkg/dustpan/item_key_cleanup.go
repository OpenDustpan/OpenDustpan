package dustpan

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/itemkeycleanup"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/backup/blobguard"
	"opendustpan.org/opendustpan/pkg/blob"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/secret"
	"opendustpan.org/opendustpan/pkg/setting"
)

const (
	// itemKeyCleanupPurpose is the name of the housekeeping purpose of the
	// orphan cleanup of item key blobs.
	itemKeyCleanupPurpose = "item-key-cleanup"
	// itemKeyCleanupScheduleName is the name of the schedule of the cleanup.
	itemKeyCleanupScheduleName = "secret.item-key-cleanup"
	// kindItemKeyCleanup is the kind of the durable operation of one run.
	kindItemKeyCleanup durable.Kind = itemKeyCleanupScheduleName
	// itemKeyCleanupEvery is the time between two runs. An orphan waits for 24
	// hours, so a shorter time would only read the listings more often.
	itemKeyCleanupEvery = 6 * time.Hour
	// itemKeyOrphanGraceKey is the read-only setting that shows how old an item
	// key blob with no record must be before the cleanup deletes it.
	itemKeyOrphanGraceKey = "itemKeys.orphanGrace"
)

// itemKeyCleanupPorts are the ports of the stores that the cleanup needs.
type itemKeyCleanupPorts struct {
	records secret.ItemKeyBlobRecords
	guard   blobguard.Leases
	entries audit.Store
	clock   blob.DatabaseClock
}

// itemKeyCleanupPortsOf returns the ports of the stores of cfg. It logs a warning
// and returns false when a store lacks one, or when cfg has no authorizer: the
// cleanup has no default for a decision.
func itemKeyCleanupPortsOf(cfg *settings, log *slog.Logger) (itemKeyCleanupPorts, bool) {
	records, hasRecords := cfg.updateStore.(secret.ItemKeyBlobRecords)
	guard, hasGuard := cfg.namespaceStore.(blobguard.Leases)
	entries, hasEntries := cfg.namespaceStore.(audit.Store)
	clock, hasClock := cfg.updateStore.(blob.DatabaseClock)
	ok := hasRecords && hasGuard && hasEntries && hasClock && cfg.authorizer != nil

	if !ok {
		log.Warn("the server cannot run the orphan cleanup of item keys: the server deletes no item key blob",
			slog.Bool("records", hasRecords), slog.Bool("guard", hasGuard), slog.Bool("audit", hasEntries),
			slog.Bool("clock", hasClock),
			slog.Bool("authorizer", cfg.authorizer != nil))
	}

	return itemKeyCleanupPorts{records: records, guard: guard, entries: entries, clock: clock}, ok
}

// newItemKeyCleaner returns the orphan cleanup of the item key blobs. It returns
// false when the server keeps no updates or no durable schedules: such a server
// writes no item key or runs no schedule. A store that lacks a port of the
// cleanup, and a server with no authorizer, log a warning and delete no blob.
func newItemKeyCleaner(svc services, cfg *settings) (*itemkeycleanup.Cleaner, bool, error) {
	if svc.namespaces == nil || cfg.updateStore == nil || cfg.durableStore == nil || cfg.blobStore == nil {
		return nil, false, nil
	}

	log := cfg.logger
	if log == nil {
		log = slog.Default()
	}

	ports, ok := itemKeyCleanupPortsOf(cfg, log)
	if !ok {
		return nil, false, nil
	}

	housekeeper, err := housekeepingPrincipalOf(itemKeyCleanupPurpose)
	if err != nil {
		return nil, false, err
	}

	refusals, err := blobRefusals(cfg, secret.ItemKeyFamily())
	if err != nil {
		return nil, false, fmt.Errorf("item key cleanup: %w", err)
	}

	blobs, err := secret.NewItemKeyBlobs(cfg.blobStore, refusals, refusals)
	if err != nil {
		return nil, false, fmt.Errorf("item key cleanup: %w", err)
	}

	cleaner, err := itemkeycleanup.New(&itemkeycleanup.Config{
		Blobs: blobs, Records: ports.records, Namespaces: svc.namespaces, Guard: ports.guard, Entries: ports.entries,
		Principal: housekeeper, Authorizer: cfg.authorizer, Logger: log, Now: cfg.now, Clock: ports.clock,
		OnDeleteWait: blobDeleteWait(cfg.observed),
	})
	if err != nil {
		return nil, false, fmt.Errorf("item key cleanup: %w", err)
	}

	return cleaner, true, nil
}

// itemKeyCleanupSchedule returns the schedule of the cleanup, or none when the
// server has no cleanup.
func (s *Server) itemKeyCleanupSchedule() []durable.ScheduleSpec {
	if s.itemKeyCleaner == nil {
		return nil
	}

	return []durable.ScheduleSpec{{
		Name: itemKeyCleanupScheduleName, Kind: kindItemKeyCleanup, Version: jobScheduleVersion,
		Interval: itemKeyCleanupEvery, Input: nil,
	}}
}

// itemKeyCleanupKind returns the runner kind of the schedule. The output of its
// step is the result of the run in JSON.
func (s *Server) itemKeyCleanupKind() []durable.KindSpec {
	if s.itemKeyCleaner == nil {
		return nil
	}

	return []durable.KindSpec{{
		Kind: kindItemKeyCleanup, Version: jobScheduleVersion, MinVersion: jobScheduleVersion,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				res, err := s.itemKeyCleaner.Run(ctx)
				if err != nil {
					return nil, fmt.Errorf("run the item key cleanup: %w", err)
				}

				out, err := json.Marshal(res)
				if err != nil {
					return nil, fmt.Errorf("item key cleanup: encode the result: %w", err)
				}

				return out, nil
			}},
		},
		EndStuck: nil,
	}}
}

// itemKeyOrphanGraceDeclaration returns the read-only setting that shows the
// grace period of the cleanup. The value is fixed: no layer can change it.
func itemKeyOrphanGraceDeclaration() setting.Declaration {
	return setting.Declaration{
		Key: itemKeyOrphanGraceKey, Level: setting.LevelInstallation, Kind: setting.KindString,
		Default: secret.ItemKeyBlobGracePeriod.String(),
		Secret:  false, Database: false, StaticCredentialHost: false, Apply: setting.ApplyRestart, Check: nil,
		ReducesSecurity: nil, Limit: 0,
		Doc: "How old an item key blob with no record must be before the schedule " + itemKeyCleanupScheduleName +
			" deletes it. The value is fixed.",
	}
}
