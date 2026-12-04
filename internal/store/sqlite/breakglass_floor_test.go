package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/principal/principaltest"
)

// TestLastBreakGlassOfNamespaceRefused runs the conformance case of the last
// break-glass person of a namespace against a new SQLite store.
func TestLastBreakGlassOfNamespaceRefused(t *testing.T) {
	t.Parallel()

	principaltest.LastBreakGlassOfNamespaceRefused(t, open(t))
}
