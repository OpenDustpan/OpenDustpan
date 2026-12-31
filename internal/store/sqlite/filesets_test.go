package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/filesets/filesetstest"
)

func TestFileSetConformance(t *testing.T) {
	t.Parallel()

	newFixture := func(t *testing.T) filesetstest.Fixture {
		t.Helper()

		s := open(t)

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

			s := open(t)

			return filesetstest.BackupFixture{Backend: s, Store: s.FileSets()}
		})
	})
}
