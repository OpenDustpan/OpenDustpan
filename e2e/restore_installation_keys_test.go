//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestOperatorRestoreThenRestart restores the backup of one installation into
// another one as the installation operator, so the access tables and most
// installation keys stay. Each installation has its own keys. The server must
// start again, which it does only when the agent HMAC key opens, and the secret
// items must be those of the backup.
func TestOperatorRestoreThenRestart(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary")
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

			operatorRestoreThenRestart(t, db)
		})
	}
}

func operatorRestoreThenRestart(t *testing.T, db e2e.Store) {
	t.Helper()

	ctx := t.Context()
	source, dest := e2e.NewEnvWithSignIn(ctx, t, e2e.NoCLI(), db), e2e.NewEnvWithSignIn(ctx, t, e2e.NoCLI(), db)

	storeAgentSecret(ctx, t, source, "from-backup")
	storeAgentSecret(ctx, t, dest, "from-live")

	id := runBackupCommand(ctx, t, source)
	copyBackupTree(t, source.BackupTargetDir(t), dest.BackupTargetDir(t))

	operator := makeOperatorToken(ctx, t, dest, "operator-keys")
	waitRestoreSucceeded(ctx, t, dest, startRestoreAs(ctx, t, dest, operator, id))
	checkServerRestart(ctx, t, dest)

	body := agentSecretsCall(ctx, t, dest, apiKeyCall{http.MethodGet, "", http.StatusOK})
	if !strings.Contains(body, `"from-backup"`) || strings.Contains(body, `"from-live"`) {
		t.Fatalf("secret items after the restore: %s, want only from-backup", body)
	}
}

func storeAgentSecret(ctx context.Context, t *testing.T, env *e2e.Env, name string) {
	t.Helper()
	agentSecretsCall(ctx, t, env, apiKeyCall{
		http.MethodPost, `{"name":"` + name + `","value":"synthetic"}`, http.StatusCreated,
	})
}

// apiKeyCall is one request to the secret items and the status that it wants.
type apiKeyCall struct {
	method string
	body   string
	want   int
}

func agentSecretsCall(ctx context.Context, t *testing.T, env *e2e.Env, c apiKeyCall) string {
	t.Helper()

	status, answer, err := env.ServerAPIStatus(ctx, c.method, "/api/agent/secrets", c.body)
	if err != nil {
		t.Fatalf("%s /api/agent/secrets: %v", c.method, err)
	}

	if status != c.want {
		t.Fatalf("%s /api/agent/secrets answers %d, want %d (%s)", c.method, status, c.want, answer)
	}

	return answer
}
