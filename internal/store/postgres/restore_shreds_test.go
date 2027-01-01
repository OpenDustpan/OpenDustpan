package postgres_test

import (
	"context"
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/store/postgres"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// DumpTable implements storetest.TableDumper.
func (f *redactionStoreFixture) DumpTable(ctx context.Context, table string) ([]string, error) {
	return postgres.DumpTable(ctx, f.Store, table)
}

// TestRestoreShredsConformance proves that a restore removes again what a
// person removed after the backup.
func TestRestoreShredsConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL restore suite", envURL)
	}

	storetest.RunRestoreShreds(t, func(t *testing.T) storetest.RestoreShredStore {
		t.Helper()

		s := open(t, base)

		return &redactionStoreFixture{Store: s, jobs: s.Jobs()}
	})
}
