//go:build e2e

package e2e_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/internal/agent"
)

// TestOperatorRestoreThenRestart restores a backup as the installation operator,
// so the access tables and most installation keys stay. The secret items of the
// backup and the live ones have different keys. The server must start again, which
// it does only when the agent HMAC key opens, and the secret items must be those of
// the backup.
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
	env := e2e.NewEnvWithSignIn(ctx, t, e2e.NoCLI(), db)

	// The server makes the key of the secret items with the first item. The
	// restore of the empty backup by a site administrator takes that key away, so
	// the next item gets a new one. An operator can restore only a backup of the
	// same installation, so the test cannot take the second key from another one.
	empty := runBackupCommand(ctx, t, env)
	storeAgentSecret(ctx, t, env, "from-backup")

	id := runBackupCommand(ctx, t, env)
	backupKey := itemKeyOf(ctx, t, env)

	restoreAsAdministrator(ctx, t, env, empty)
	storeAgentSecret(ctx, t, env, "from-live")

	if itemKeyOf(ctx, t, env) == backupKey {
		t.Fatal("the live secret items have the key of the backup, want a new key")
	}

	operator := makeOperatorToken(ctx, t, env, "operator-keys")
	waitRestoreSucceeded(ctx, t, env, startRestoreAs(ctx, t, env, operator, id))
	checkServerRestart(ctx, t, env)

	if itemKeyOf(ctx, t, env) != backupKey {
		t.Fatal("the restored secret items do not have the key of the backup")
	}

	body := agentSecretsCall(ctx, t, env, apiKeyCall{http.MethodGet, "", http.StatusOK})
	if !strings.Contains(body, `"from-backup"`) || strings.Contains(body, `"from-live"`) {
		t.Fatalf("secret items after the restore: %s, want only from-backup", body)
	}
}

// restoreAsAdministrator restores backupID with the token of the environment,
// which has server:restore-access, and waits for the end.
func restoreAsAdministrator(ctx context.Context, t *testing.T, env *e2e.Env, backupID string) {
	t.Helper()

	status, body, err := env.ServerAPIStatus(
		ctx, http.MethodPost, "/api/dustpan/v1/restores", `{"backupID":"`+backupID+`"}`,
	)
	if err != nil || status != http.StatusAccepted {
		t.Fatalf("start restore of %s = %d, %v, want %d (%s)", backupID, status, err, http.StatusAccepted, body)
	}

	var doc restoreStartDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.ID == "" {
		t.Fatalf("decode restore start %q: %v", body, err)
	}

	waitRestoreSucceeded(ctx, t, env, doc.ID)
}

// itemKeyOf returns the sealed key of the secret items from the database. No API
// gives this key. The caller only compares it and does not print it.
func itemKeyOf(ctx context.Context, t *testing.T, env *e2e.Env) string {
	t.Helper()

	const read = "SELECT ciphertext FROM installation_secret_keys WHERE scope_id = $1"

	var key []byte

	dsn := env.DatabaseURL(t)

	path, ok := strings.CutPrefix(dsn, "sqlite:")
	if !ok {
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Fatalf("connect to the database: %v", err)
		}

		err = errors.Join(
			conn.QueryRow(ctx, read, agent.SecretItemsScope).Scan(&key), conn.Close(context.WithoutCancel(ctx)),
		)
		if err != nil {
			t.Fatalf("read the key of the secret items: %v", err)
		}

		return string(key)
	}

	query := url.Values{}
	query.Add("_pragma", "busy_timeout(10000)")

	conn, err := sql.Open("sqlite3", (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String())
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	err = errors.Join(conn.QueryRowContext(ctx, read, agent.SecretItemsScope).Scan(&key), conn.Close())
	if err != nil {
		t.Fatalf("read the key of the secret items: %v", err)
	}

	return string(key)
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
