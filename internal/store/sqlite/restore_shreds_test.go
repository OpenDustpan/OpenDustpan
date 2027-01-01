package sqlite_test

import (
	"context"
	"testing"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// DumpTable implements storetest.TableDumper.
func (f *redactionStoreFixture) DumpTable(ctx context.Context, table string) ([]string, error) {
	return sqlite.DumpTable(ctx, f.Store, table)
}

// TestRestoreShredsConformance proves that a restore removes again what a
// person removed after the backup.
func TestRestoreShredsConformance(t *testing.T) {
	t.Parallel()

	storetest.RunRestoreShreds(t, func(t *testing.T) storetest.RestoreShredStore {
		t.Helper()

		s := open(t)

		return &redactionStoreFixture{Store: s, jobs: s.Jobs()}
	})
}
