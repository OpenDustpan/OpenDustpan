package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/backup/backuptest"
)

// TestAgentRestoreConformance runs the agent record cases of the backup and
// restore conformance suite.
func TestAgentRestoreConformance(t *testing.T) {
	t.Parallel()

	backuptest.RunAgentRestore(t, func(t *testing.T) backuptest.AgentRestoreStore {
		t.Helper()

		store, ok := openBackup(t).(backuptest.AgentRestoreStore)
		if !ok {
			t.Fatal("the SQLite store keeps no agent restore ports")
		}

		return store
	})
}
