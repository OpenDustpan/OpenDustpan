//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// instanceNameRows is the body of GET /api/server/instances that the instance
// name step reads.
type instanceNameRows struct {
	Instances []instanceNameRow `json:"instances"`
}

// instanceNameRow is one version row of instanceNameRows.
type instanceNameRow struct {
	ID            string `json:"id"`
	BinaryVersion string `json:"binaryVersion"`
}

// TestBinaryInstanceNameKeepsOneRow proves the user path of --instance-name:
// a server with a stable instance name that a SIGKILL stops leaves its row,
// and the next start with the same name replaces that row. So the instances
// route lists one row for the name, and no stale row stays.
func TestBinaryInstanceNameKeepsOneRow(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("the step kills the real server binary, so it needs E2E_SERVER=binary")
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

			ctx := t.Context()
			env := e2e.NewEnv(ctx, t, e2e.NoCLI(), db)

			if env.HAEnabled() {
				t.Skip("the step restarts one server process; several instances use their own names")
			}

			// A clean stop deletes the row of the first start.
			env.StopServer(ctx, t)
			env.SetInstanceName("server-a")
			env.StartServer(ctx, t)

			requireInstanceRows(t, env, "after the first start with the name")

			env.KillServer(t)
			env.StartServer(ctx, t)

			requireInstanceRows(t, env, "after the SIGKILL and the start with the same name")
		})
	}
}

// requireInstanceRows fails unless the instances route lists exactly one row,
// the row of the instance name server-a.
func requireInstanceRows(t *testing.T, env *e2e.Env, when string) {
	t.Helper()

	status, body, err := env.ServerAPIStatus(t.Context(), http.MethodGet, "/api/server/instances", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET /api/server/instances %s = %d, %v, want 200:\n%s", when, status, err, body)
	}

	var rows instanceNameRows
	if err := json.Unmarshal([]byte(body), &rows); err != nil {
		t.Fatalf("decode the instances %s: %v:\n%s", when, err, body)
	}

	if len(rows.Instances) != 1 || rows.Instances[0].ID != "server-a" {
		t.Fatalf("the instances route %s lists %+v, want one row server-a:\n%s", when, rows.Instances, body)
	}
}
