//go:build e2e

package e2e_test

import (
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestServerRestartOutlivesItsSubtest proves that a server that a subtest
// starts again serves until the test that made the environment ends. The
// subtest passes its own test and its own context, and both end first.
func TestServerRestartOutlivesItsSubtest(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary: the test restarts the server")
	}

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			restartInSubtest(t, e2e.NewEnv(t.Context(), t, e2e.NoCLI(), db))
		})
	}
}

// restartInSubtest restarts the server of env in a subtest, and fails unless
// the server still serves after the subtest.
func restartInSubtest(t *testing.T, env *e2e.Env) {
	t.Helper()

	t.Run("restart", func(t *testing.T) {
		env.StopServer(t.Context(), t)
		env.StartServer(t.Context(), t)
		checkReady(t.Context(), t, env)
	})

	checkReady(t.Context(), t, env)
}
