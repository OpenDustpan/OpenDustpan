package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/remoterun/remoteruntest"
)

func TestRemoteRunStoreConformance(t *testing.T) {
	t.Parallel()

	remoteruntest.RunStore(t, func(t *testing.T) remoteruntest.Backend {
		t.Helper()

		return open(t)
	})
}

func TestRemoteRunBackupAndPurge(t *testing.T) {
	t.Parallel()

	newStore := func(t *testing.T) remoteruntest.BackupStore {
		t.Helper()

		return open(t)
	}

	remoteruntest.RunBackup(t, newStore)
	remoteruntest.RunPurge(t, newStore)
}
