package sqlite_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/principal/principaltest"
)

// TestBreakGlassSignInConformance runs the suite of the break-glass sign-in
// read.
func TestBreakGlassSignInConformance(t *testing.T) {
	t.Parallel()

	principaltest.RunBreakGlassSignIns(t, func(t *testing.T) principal.Store {
		t.Helper()

		return open(t)
	})
}
