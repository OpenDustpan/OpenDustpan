package dustpan

import (
	"context"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/internal/lockwatchsvc"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/notify"
)

// lockWatchOf returns the check of the locks that are held for too long, or
// nil when the server keeps no namespaces, no inventory, no settings or no
// notification outbox. Without one of them the check has nothing to read or no
// place to report, and the server sends no lock.held-too-long notification.
func lockWatchOf(cfg *settings) *lockwatchsvc.Service {
	outbox, ok := cfg.sinks.store.(notify.Outbox)
	if !ok || outbox == nil || cfg.namespaceStore == nil || cfg.inventoryReader == nil {
		return nil
	}

	settingsSvc := newSettingService(cfg, cfg.namespaceStore)
	if settingsSvc == nil {
		return nil
	}

	svc, err := lockwatchsvc.New(lockwatchsvc.Config{
		Namespaces: cfg.namespaceStore, Units: cfg.inventoryReader, Settings: settingsSvc, Outbox: outbox,
		Now: cfg.now, Log: cfg.logger,
	})
	if err != nil {
		// Defense in depth: the checks above give New each dependency. A
		// config that New refuses gives no check, and the start log names it.
		cfg.logger.Error("lock watch: the check of long-held locks is off", slog.String("error", err.Error()))

		return nil
	}

	return svc
}

// lockWatchSchedule returns the schedule of the check, or none when the
// server has no check.
func (s *Server) lockWatchSchedule() []durable.ScheduleSpec {
	if s.lockWatch == nil {
		return nil
	}

	return []durable.ScheduleSpec{{
		Name: lockwatchsvc.ScheduleName, Kind: lockwatchsvc.Kind, Version: lockwatchsvc.Version,
		Interval: lockwatchsvc.Interval, Input: nil,
	}}
}

// lockWatchKind returns the runner kind of the check. Its step returns the
// error of a run, so the runner counts a failed run as a failed attempt and
// tries again.
func (s *Server) lockWatchKind() []durable.KindSpec {
	if s.lockWatch == nil {
		return nil
	}

	return []durable.KindSpec{{
		Kind: lockwatchsvc.Kind, Version: lockwatchsvc.Version, MinVersion: lockwatchsvc.Version,
		Steps: []durable.Step{
			{Name: jobStepName, Run: func(ctx context.Context, _ durable.StepContext) ([]byte, error) {
				if err := s.lockWatch.CheckAll(ctx); err != nil {
					return nil, fmt.Errorf("lock watch: %w", err)
				}

				return nil, nil
			}},
		},
		EndStuck: nil,
	}}
}
