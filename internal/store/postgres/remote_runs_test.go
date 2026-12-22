package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/internal/remoterun/remoteruntest"
)

func TestRemoteRunStoreConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	remoteruntest.RunStore(t, func(t *testing.T) remoteruntest.Backend {
		t.Helper()

		return open(t, base)
	})
}

func TestRemoteRunBackupAndPurge(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL remote run tests", envURL)
	}

	newStore := func(t *testing.T) remoteruntest.BackupStore {
		t.Helper()

		return open(t, base)
	}

	remoteruntest.RunBackup(t, newStore)
	remoteruntest.RunPurge(t, newStore)
}
