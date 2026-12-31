package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/filesets/filesetstest"
)

func TestFileSetConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL file set tests", envURL)
	}

	newFixture := func(t *testing.T) filesetstest.Fixture {
		t.Helper()

		s := open(t, base)

		return filesetstest.Fixture{Backend: s, Store: s.FileSets()}
	}

	t.Run("store", func(t *testing.T) {
		t.Parallel()
		filesetstest.RunStore(t, newFixture)
	})
	t.Run("vault", func(t *testing.T) {
		t.Parallel()
		filesetstest.RunVault(t, newFixture)
	})
	t.Run("redactor", func(t *testing.T) {
		t.Parallel()
		filesetstest.RunRedactor(t, newFixture)
	})
	t.Run("backup", func(t *testing.T) {
		t.Parallel()
		filesetstest.RunBackup(t, func(t *testing.T) filesetstest.BackupFixture {
			t.Helper()

			s := open(t, base)

			return filesetstest.BackupFixture{Backend: s, Store: s.FileSets()}
		})
	})
}
