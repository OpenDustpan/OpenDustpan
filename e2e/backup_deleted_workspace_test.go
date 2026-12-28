//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"runtime"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestBackupOfADeletedWorkspace proves that a workspace that a person deleted,
// and can still bring back, stops neither a backup nor the restore of an earlier
// backup, and that the backup holds its state: after a restore of that backup a
// person brings the workspace back and the CLI reads its state. It runs only with E2E_SERVER=binary, on every store
// under test.
func TestBackupOfADeletedWorkspace(t *testing.T) {
	t.Parallel()

	if !e2e.UseBinaryServer() {
		t.Skip("needs E2E_SERVER=binary: the restore worker runs in the server binary")
	}

	if runtime.GOOS != "linux" {
		// OpenTofu must trust the test server's certificate, and Go honors
		// SSL_CERT_FILE only on Linux.
		t.Skipf("the OpenTofu suite needs Linux, not %s", runtime.GOOS)
	}

	cli := installOneVersion(t, e2e.OpenTofu())

	for _, store := range databasesUnderTest(t) {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			backupDeletedWorkspaceScenario(t, cli, store)
		})
	}
}

// backupDeletedWorkspaceScenario runs the steps of
// TestBackupOfADeletedWorkspace on store.
func backupDeletedWorkspaceScenario(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	ctx := t.Context()
	env := e2e.NewEnv(ctx, t, cli, store)
	env.WriteRemoteProject(t)

	for _, s := range []e2e.StepSpec{
		failStep("remote init", outputContains("No existing workspaces"), "init", "-input=false", "-no-color"),
		step("workspace new prod", nil, "workspace", "new", e2e.RemoteProd, "-no-color"),
		step("remote apply prod", nil, "apply", "-input=false", "-auto-approve", "-no-color"),
		step("remote state pull prod", contains(`"greeting"`), "state", "pull", "-no-color"),
		step("workspace new dev", nil, "workspace", "new", e2e.RemoteDev, "-no-color"),
	} {
		env.RemoteStep(ctx, t, s)
	}

	id, err := remoteWorkspaceID(ctx, env, remoteProdName)
	if err != nil {
		t.Fatalf("read the ID of the workspace: %v", err)
	}

	target := unitTarget{org: e2e.Namespace, tool: "opentofu", id: id}
	earlier := haStartBackup(ctx, t, env)
	waitBackupSucceeded(ctx, t, env, earlier)
	deleteProd(ctx, t, env)

	// The restore first takes a backup of the live data, which holds the
	// deleted workspace. The restored data holds the live workspace.
	mustKeptRestore(ctx, t, env, env.TokenA(), `{"backupID":"`+earlier+`"}`)
	readProd(ctx, t, env, "the restore of the backup before the delete")
	deleteProd(ctx, t, env)

	after := haStartBackup(ctx, t, env)
	waitBackupSucceeded(ctx, t, env, after)
	mustKeptRestore(ctx, t, env, env.TokenA(), `{"backupID":"`+after+`"}`)

	back := restoreCase{newName: "", wantName: remoteProdName, want: http.StatusOK}
	if err := checkRestore(ctx, env, target, back); err != nil {
		t.Fatalf("bring the workspace back after the restore: %v", err)
	}

	readProd(ctx, t, env, "the restore of the backup after the delete")
}

// deleteProd deletes the workspace prod with the CLI, from the workspace dev.
func deleteProd(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	env.RemoteStep(ctx, t, step("select dev", nil, "workspace", "select", e2e.RemoteDev, "-no-color"))
	env.RemoteStep(ctx, t, step(
		"delete prod", nil, "workspace", "delete", "-force", e2e.RemoteProd, "-no-color",
	))
}

// readProd reads the state of the workspace prod with the CLI after when.
func readProd(ctx context.Context, t *testing.T, env *e2e.Env, when string) {
	t.Helper()

	env.RemoteStep(ctx, t, step("select prod after "+when, nil, "workspace", "select", e2e.RemoteProd, "-no-color"))
	env.RemoteStep(ctx, t, step("pull the state of prod after "+when, contains(`"greeting"`),
		"state", "pull", "-no-color"))
}
