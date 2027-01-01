package postgres_test

import (
	"context"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/internal/unmanaged"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// RunnerPorts implements storetest.RunnerSeeder.
func (s *backupStore) RunnerPorts() storetest.RunnerPorts {
	r := s.Runners()

	return storetest.RunnerPorts{Pools: r, Members: r, Sessions: r, Proxy: r}
}

// SeedRunnerControlRows implements storetest.RunnerSeeder.
func (s *backupStore) SeedRunnerControlRows(ctx context.Context, runnerID string) error {
	return postgres.SeedRunnerControlRows(ctx, s.Store, runnerID)
}

// CountRunnerControlRows implements storetest.RunnerSeeder.
func (s *backupStore) CountRunnerControlRows(ctx context.Context) (map[string]int64, error) {
	return postgres.CountRunnerControlRows(ctx, s.Store)
}

// TableColumns implements storetest.TableColumner.
func (s *backupStore) TableColumns(ctx context.Context, table string) ([]string, error) {
	return postgres.ColumnsForTest(ctx, s.Store, table)
}

// DumpTable implements storetest.TableDumper.
func (s *backupStore) DumpTable(ctx context.Context, table string) ([]string, error) {
	return postgres.DumpTable(ctx, s.Store, table)
}

// UseSweepTargets gives the store of the sweep targets to use, a case of the
// restore suite.
func (s *backupStore) UseSweepTargets(use func(unmanaged.ScanStore)) { use(s.UnmanagedScans()) }

// SettingGapPorts gives the ports of the settings that a restore brings back.
func (s *backupStore) SettingGapPorts() storetest.SettingGapPorts {
	return storetest.SettingGapPorts{Filters: s.SourceFilters(), Sharing: s.OutputSharing(), Units: s.UnitSettings()}
}
