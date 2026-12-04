package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup/backuptest"
)

// TestAgentRestoreConformance runs the agent record cases of the backup and
// restore conformance suite.
func TestAgentRestoreConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	backuptest.RunAgentRestore(t, func(t *testing.T) backuptest.AgentRestoreStore {
		t.Helper()

		store, ok := any(openBackup(t, base)).(backuptest.AgentRestoreStore)
		if !ok {
			t.Fatal("the PostgreSQL store keeps no agent restore ports")
		}

		return store
	})
}
