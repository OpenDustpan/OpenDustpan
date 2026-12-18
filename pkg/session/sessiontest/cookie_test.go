package sessiontest_test

import (
	"testing"

	"opendustpan.org/opendustpan/pkg/session/sessiontest"
)

// TestCookieSuites runs the suites of the cookie ports with no adapter, so
// that each case shows as skipped until an adapter runs them.
func TestCookieSuites(t *testing.T) {
	t.Parallel()

	t.Run("ProofVerifier", func(t *testing.T) {
		t.Parallel()
		sessiontest.RunProofVerifier(t, nil)
	})
	t.Run("CookieSessions", func(t *testing.T) {
		t.Parallel()
		sessiontest.RunCookieSessions(t, nil)
	})
	t.Run("NoSessionAtRest", func(t *testing.T) {
		t.Parallel()
		sessiontest.RunNoSessionAtRest(t, nil)
	})
}
