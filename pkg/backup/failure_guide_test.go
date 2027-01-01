package backup_test

import (
	"os"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestGuideNamesEachFailureCause fails when a cause has no line in the table of
// the backup guide.
func TestGuideNamesEachFailureCause(t *testing.T) {
	t.Parallel()

	guide, err := os.ReadFile("../../docs/guides/backup-restore-upgrade.md")
	if err != nil {
		t.Fatalf("read the guide: %v", err)
	}

	for _, cause := range backup.FailureCauses() {
		if !strings.Contains(string(guide), "\n| `"+string(cause)+"` | ") {
			t.Errorf("the guide has no line for the cause %q", cause)
		}
	}
}
