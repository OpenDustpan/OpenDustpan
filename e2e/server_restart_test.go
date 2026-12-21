//go:build e2e

package e2e_test

import (
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestServerRestartOutlivesItsSubtest proves that a server that a subtest
// starts again serves until the test that made the environment ends. The
// subtest passes its own test and its own context, and both end first.
//
//nolint:tparallel // The check after the subtest needs its restart, so the subtest cannot be parallel.
func TestServerRestartOutlivesItsSubtest(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary: the test restarts the server")
	}

	env := e2e.NewEnv(t.Context(), t, e2e.NoCLI(), e2e.StoreSQLite)

	// The subtest is not parallel: the check after it needs its restart.
	t.Run("restart", func(t *testing.T) {
		env.StopServer(t.Context(), t)
		env.StartServer(t.Context(), t)
		checkReady(t.Context(), t, env)
	})

	checkReady(t.Context(), t, env)
}
