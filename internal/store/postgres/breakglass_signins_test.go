package postgres_test

import (
	"os"
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
)

// TestBreakGlassSignInConformance runs the suite of the break-glass sign-in
// read.
func TestBreakGlassSignInConformance(t *testing.T) {
	t.Parallel()

	base := os.Getenv(envURL)
	if base == "" {
		t.Skipf("set %s to run the PostgreSQL conformance suite", envURL)
	}

	principaltest.RunBreakGlassSignIns(t, func(t *testing.T) principal.Store {
		t.Helper()

		return open(t, base)
	})
}
