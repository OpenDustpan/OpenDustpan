package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/pkg/principal/principaltest"
)

// TestLastBreakGlassOfNamespaceRefused runs the conformance case of the last
// break-glass person of a namespace against a new PostgreSQL store.
func TestLastBreakGlassOfNamespaceRefused(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance case", envURL)
	}

	principaltest.LastBreakGlassOfNamespaceRefused(t, open(t, base))
}
