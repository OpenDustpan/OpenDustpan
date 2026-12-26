//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/e2e"
)

// TestRestartAfterRestoreInMaintenance proves that a server starts again after
// a restore while the installation is in maintenance mode, and that a person
// then leaves the mode with an access token. The restore empties the session key
// ring, and nothing writes in the mode, so the ring stays empty until the leave.
// The server then makes one version with no restart. The test needs the real
// server binary, because the in-process server cannot restart. With
// E2E_INSTANCES, all instances of the installation restart.
func TestRestartAfterRestoreInMaintenance(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" || !e2e.UseBinaryServer() {
		t.Skip("the restart needs the server binary on Linux: set E2E_SERVER=binary")
	}

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	cli, err := sharedFetcher(t).Install(installCtx, e2e.Pulumi(), e2e.Pulumi().Single())
	if err != nil {
		t.Fatalf("install the Pulumi CLI: %v", err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			restartAfterRestore(t, e2e.NewEnv(t.Context(), t, cli, db))
		})
	}
}

// restartAfterRestore runs the steps on one store: a backup, an enter of
// maintenance mode, a restore, a stop of every instance, a start, and a leave.
// The log of the audit shows the new version before a request reads the ring,
// so the reload of the server made it.
func restartAfterRestore(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	checkReady(ctx, t, env)

	before := envRing(ctx, t, env)
	backupID := startBackupForCheck(ctx, t, env)

	if status, _, body := enterMaintenance(ctx, t, env, ""); status != http.StatusOK {
		t.Fatalf("enter maintenance mode = %d, want %d (%s)", status, http.StatusOK, body)
	}

	waitRestoreSucceeded(ctx, t, env, startRestoreAs(ctx, t, env, env.TokenA(), backupID))

	env.StopServer(ctx, t)
	env.StartServer(ctx, t)
	checkReady(ctx, t, env)

	if got := getMaintenanceState(ctx, t, env); got != "maintenance" {
		t.Fatalf("installation state after the restart = %q, want maintenance", got)
	}

	if ring := envRing(ctx, t, env); len(ring.Keys) != 0 {
		t.Fatalf("ring in maintenance mode = %+v, want no version", ring.Keys)
	}

	const reason = `{"reason":"in the mode"}`

	status, body, err := env.ServerAPIStatus(ctx, http.MethodPost, sessionKeysPath+"/rotate", reason)
	if err != nil || status != http.StatusServiceUnavailable {
		t.Fatalf("rotate in maintenance mode = %d, %v, want %d (%s)", status, err, http.StatusServiceUnavailable, body)
	}

	leaveMaintenance(ctx, t, env)
	waitForMaintenanceServe(ctx, t, env)

	id := waitRestoredKey(ctx, t, env, keyIDs(before))

	if !env.HAEnabled() {
		return
	}

	for i := range env.HA(t).Size() {
		status, body, err := env.InstanceServerAPIGet(ctx, i, sessionKeysPath)
		if err != nil || status != http.StatusOK || strings.Count(body, `"sealsFrom"`) != 1 ||
			!strings.Contains(body, id) {
			t.Fatalf("instance %d: ring = %d, %v, want only the version %s (%s)", i, status, err, id, body)
		}
	}
}

// waitRestoredKey waits until the audit log names a version of the ring that
// is not in before, and returns it. The ring must then list only this version.
func waitRestoredKey(ctx context.Context, t *testing.T, env *e2e.Env, before []string) string {
	t.Helper()

	object := regexp.MustCompile(`"object":"session-key:(sk-[a-z0-9]+)"`)

	// The server reloads its ring each minute.
	deadline, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	for {
		status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, "/api/audit/entries?organization=@server", "")
		if err != nil || status != http.StatusOK {
			t.Fatalf("audit entries = %d, %v (%s)", status, err, body)
		}

		for _, match := range object.FindAllStringSubmatch(body, -1) {
			id := match[1]
			if slices.Contains(before, id) {
				continue
			}

			ring := envRing(ctx, t, env)
			if len(ring.Keys) != 1 || ring.Keys[0].State != "sealing" || ring.Keys[0].KeyID != id {
				t.Fatalf("ring = %+v, want only the version %s, which seals", ring.Keys, id)
			}

			return id
		}

		select {
		case <-deadline.Done():
			t.Fatalf("the server made no session key within 2 minutes after the leave: %v", deadline.Err())
		case <-tick.C:
		}
	}
}

// envRing reads the session key ring of env.
func envRing(ctx context.Context, t *testing.T, env *e2e.Env) ringDoc {
	t.Helper()

	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, sessionKeysPath, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET %s = %d, %v, want %d (%s)", sessionKeysPath, status, err, http.StatusOK, body)
	}

	var doc ringDoc
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode the ring %q: %v", body, err)
	}

	return doc
}
