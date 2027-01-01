//go:build e2e

package e2e_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/e2e"
)

// restoredJobID is the job of the step.
const restoredJobID = "job-e2erestore"

// TestRestoreDuringAnApply proves what a second person meets after the restore
// of a backup that was made during an apply of a job: the job ended failed,
// `tofu apply` stops at the lock of the restore, and it passes after `tofu
// force-unlock`. It runs a restore that replaces the access tables and a restore
// that keeps them. It runs only with E2E_SERVER=binary, on every store under
// test.
func TestRestoreDuringAnApply(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skipf("the restore step needs Linux, not %s: OpenTofu must trust the test certificate", runtime.GOOS)
	}

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary: the restore worker runs in the server binary")
	}

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	cli, err := sharedFetcher(t).Install(installCtx, e2e.OpenTofu(), e2e.OpenTofu().Single())
	if err != nil {
		t.Fatalf("install OpenTofu: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()
			skipWithoutPostgres(t, db)

			env := e2e.NewEnvWithSignIn(t.Context(), t, cli, db)
			checkReady(t.Context(), t, env)
			restoreDuringAnApply(t, env)
		})
	}
}

func restoreDuringAnApply(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	apply := []string{"apply", "-input=false", "-auto-approve", "-no-color"}

	env.Step(ctx, t, step("init", nil, "init", "-input=false", "-no-color"))
	env.Step(ctx, t, step("apply before the backup", nil, apply...))

	operator := makeOperatorToken(ctx, t, env, "operator-jobs")
	unitID := env.WorkspaceID(ctx, t)

	// The maintenance mode stops the reconcile, so the job stays as it is until
	// the backup holds it.
	if status, _, body := enterMaintenance(ctx, t, env, ""); status != http.StatusOK {
		t.Fatalf("enter maintenance mode = %d: %s", status, body)
	}

	insertRunningApply(t, env, unitID)
	backupID := startBackupForCheck(ctx, t, env)

	for _, restore := range []struct{ name, token, live string }{
		// The job runs in the live data at the first restore only: that restore
		// ends it.
		{"a restore that replaces the access tables", env.TokenA(), `"live":{"state":"running","step":"apply"}`},
		{"a restore that keeps the access tables", operator, ""},
	} {
		id := startRestoreAs(ctx, t, env, restore.token, backupID)
		waitRestoreSucceeded(ctx, t, env, id)
		wantAnswer(t, env, restore.name, "/api/dustpan/v1/restores/"+id,
			`"jobs":{"canceled":0,"failed":1,"lockedWorkspaces":1}`)
		leaveMaintenance(ctx, t, env)
		answer := wantAnswer(t, env, restore.name, jobPath(e2e.Namespace, restoredJobID),
			`"state":"failed"`, `"stateInBackup":"running"`, "the result is not known")
		if restore.live == "" && strings.Contains(answer, `"live":`) {
			t.Fatalf("%s: the second restore kept a live change: %s", restore.name, answer)
		}
		if restore.live != "" && !strings.Contains(answer, restore.live) {
			t.Fatalf("%s: missing %s in %s", restore.name, restore.live, answer)
		}

		refused := step(restore.name+": apply under the lock", nil, apply...)
		refused.Fail = true

		if res := env.Step(ctx, t, refused); !strings.Contains(res.Stdout+res.Stderr, "locked") {
			t.Fatalf("%s: the refused apply does not name the lock:\n%s%s", restore.name, res.Stdout, res.Stderr)
		}

		env.Step(ctx, t, step(restore.name+": force-unlock", nil,
			"force-unlock", "-force", e2e.Namespace+"/"+e2e.Workspace))
		env.Step(ctx, t, step(restore.name+": apply after the force-unlock", nil, apply...))

		if status, _, body := enterMaintenance(ctx, t, env, ""); status != http.StatusOK {
			t.Fatalf("%s: enter maintenance mode again = %d: %s", restore.name, status, body)
		}
	}

	leaveMaintenance(ctx, t, env)
}

// wantAnswer reads path and checks that the answer holds each text of wants.
func wantAnswer(t *testing.T, env *e2e.Env, step, path string, wants ...string) string {
	t.Helper()

	status, body, err := env.ServerAPIStatus(t.Context(), http.MethodGet, path, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("%s: GET %s = %d, %v: %s", step, path, status, err, body)
	}

	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Fatalf("%s: GET %s = %s, want %s", step, path, body, want)
		}
	}

	return body
}

// runningApplyBody returns the stored body of an apply job on the workspace
// unitID, whose step that changes resources began and did not end.
func runningApplyBody(unitID string) string {
	return fmt.Sprintf(`{"spec":{"unit":{"tool":"opentofu","namespace":%q,"name":%q,"unitID":%q},`+
		`"operation":"apply","purpose":"","executor":"runner",`+
		`"location":{"connection":"","repository":"acme/infra","ref":"main","directory":"net","revision":""},`+
		`"locationSource":"request","steps":[{"name":"apply","role":"tool","phase":"apply","args":["tofu","apply"],`+
		`"changesResources":true}],"pool":"rpl-e2e","profile":""},"reason":"",`+
		`"phases":[{"kind":"plan"},{"kind":"apply","claims":1,"startedAt":"2026-01-02T03:04:05Z",`+
		`"steps":[{"name":"apply","token":1,"startedAt":"2026-01-02T03:04:06Z"}]}],`+
		`"startedBy":"alice","source":"api","agent":"","agentMode":"","verification":"","requestHash":""}`,
		e2e.Namespace, e2e.Workspace, unitID)
}

// insertRunningApply writes the job to the database of the server with direct
// SQL: the server starts plan jobs only, so no route makes an apply job.
func insertRunningApply(t *testing.T, env *e2e.Env, unitID string) {
	t.Helper()

	const insert = `INSERT INTO jobs (id, namespace_id, unit_id, seq, state, wait, current_phase, current_changes,
current_operation, idempotency_key, version, body, created_at_ms, updated_at_ms, state_changed_at_ms)
SELECT $1, id, $2, 9000, 'running', '', 1, %s, '', '', 1, $3, 1700000000000, 1700000000000, 1700000000000
FROM namespaces WHERE name = $4`

	ctx := t.Context()
	args := []any{restoredJobID, unitID, runningApplyBody(unitID), e2e.Namespace}
	dsn := env.DatabaseURL(t)

	if path, ok := strings.CutPrefix(dsn, "sqlite:"); ok {
		query := url.Values{"_pragma": {"busy_timeout(10000)"}}

		conn, err := sql.Open("sqlite3", (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String())
		if err != nil {
			t.Fatalf("open the database: %v", err)
		}

		defer func() {
			if closeErr := conn.Close(); closeErr != nil {
				t.Errorf("close the database: %v", closeErr)
			}
		}()

		if _, err = conn.ExecContext(ctx, fmt.Sprintf(insert, "1"), args...); err != nil {
			t.Fatalf("insert the job: %v", err)
		}

		return
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to the database: %v", err)
	}

	defer func() {
		if closeErr := conn.Close(context.WithoutCancel(ctx)); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	}()

	if _, err = conn.Exec(ctx, fmt.Sprintf(insert, "TRUE"), args...); err != nil {
		t.Fatalf("insert the job: %v", err)
	}
}
