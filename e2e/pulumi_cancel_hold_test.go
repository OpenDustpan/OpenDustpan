//go:build e2e

package e2e_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestPulumiCancelUnderHold checks that the real CLI prints the command
// that releases the hold and leaves the update with its original lease.
func TestPulumiCancelUnderHold(t *testing.T) {
	t.Parallel()

	tool := e2e.Pulumi()
	cli := installCLI(t, tool, tool.Single())
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnv(t.Context(), t, cli, store)
			pulumiCancelUnderHold(t, env)
		})
	}
}

func pulumiCancelUnderHold(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	qualified := e2e.Namespace + "/" + e2e.Project + "/" + stackName
	env.Step(ctx, t, step("login", contains(env.URL), "login"))
	env.Step(ctx, t, step("stack init", nil, "stack", "init", qualified))

	id, status, err := env.StackID(ctx, e2e.Namespace, e2e.Project, stackName)
	if err != nil || status != http.StatusOK || id == "" {
		t.Fatalf("read stack ID: status %d, error %v", status, err)
	}

	update := env.StartHeldUpdate(ctx, t, e2e.Namespace, e2e.Project, stackName)
	// The subtest closes its database connection before the binary restarts.
	if e2e.UseBinaryServer() {
		env.StopServer(ctx, t)
	}
	t.Run("open hold", func(t *testing.T) {
		env.OpenStackHold(t, id)
	})
	if e2e.UseBinaryServer() {
		env.StartServer(ctx, t)
	}

	command := "opendustpan units release-hold --namespace " + e2e.Namespace + " " + id + " --reason TEXT"
	env.Step(ctx, t, failStep("cancel under a hold", outputContains(command),
		"cancel", "--yes", "--stack", qualified))

	path := "/api/stacks/" + qualified + "/update/" + update.ID + "/cancel"
	entries := env.Recorder.Entries()
	for i := range entries {
		entry := &entries[i]
		if entry.Method == http.MethodPost && entry.Path == path && entry.Status == http.StatusConflict {
			env.EndHeldUpdate(ctx, t, update, "failed")

			return
		}
	}
	t.Fatal("the server did not answer the cancel of the held update with 409")
}
