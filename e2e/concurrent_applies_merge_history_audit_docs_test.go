//go:build e2e

package e2e_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// Use the endpoint examples from the guide in the live history and audit checks.
func mergeGuidePath(t *testing.T, prefix, placeholder, id string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot(t), "docs", "guides", "merge-history-and-audit.md"))
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(raw)) {
		path := strings.Trim(strings.TrimSpace(line), "`")
		if strings.HasPrefix(path, prefix) && strings.Contains(path, placeholder) {
			return strings.NewReplacer("acme", e2e.Namespace, placeholder, id, "2026-12-16T12:00:00Z", "2100-01-01T00:00:00Z").
				Replace(path)
		}
	}
	t.Fatalf("missing guide example for %s", prefix)
	return ""
}
