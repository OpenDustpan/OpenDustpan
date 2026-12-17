//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"runtime"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestStateClientEncrypted reads both state version routes after real
// OpenTofu applies in separate plain and encrypted workspaces.
func TestStateClientEncrypted(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skipf("the OpenTofu suite needs Linux, not %s", runtime.GOOS)
	}

	cli := installOneVersion(t, e2e.OpenTofu())

	eachShareStore(t, func(t *testing.T, db e2e.Store) {
		t.Helper()

		ctx := t.Context()
		env := e2e.NewEnv(ctx, t, cli, db)

		apply := func(name, dir string) {
			t.Helper()

			env.StepIn(ctx, t, dir, step("init "+name, nil, "init", "-input=false", "-no-color"))
			env.StepIn(ctx, t, dir, step("apply "+name, nil, "apply", "-input=false", "-auto-approve", "-no-color"))
		}

		apply(e2e.Workspace, env.ProjectDir())
		apply(shareEncrypted, writeShareConfig(t, tofuEncryptedProducerConfig(env.Host())))

		checkStateClientEncrypted(ctx, t, env, []clientEncryptedUnit{
			{name: e2e.Workspace, id: env.WorkspaceIDByName(ctx, t, e2e.Workspace), want: "false"},
			{name: shareEncrypted, id: env.WorkspaceIDByName(ctx, t, shareEncrypted), want: "true"},
		})
	})
}

// clientEncryptedUnit is one workspace that the real OpenTofu CLI applied, and
// the client-encrypted attribute that its state versions must show.
type clientEncryptedUnit struct {
	name string
	id   string
	// want is the raw attribute: "true" or "false".
	want string
}

// checkStateClientEncrypted proves that the state versions of each unit show
// the boolean attribute client-encrypted: true for a state that the OpenTofu
// CLI encrypted, false for a plain state. The administrator, who holds
// unit:read, reads the current state version and the list of state versions.
// Every state version of one unit has the same answer, so the check needs no
// order.
func checkStateClientEncrypted(ctx context.Context, t *testing.T, env *e2e.Env, units []clientEncryptedUnit) {
	t.Helper()

	for _, u := range units {
		current := shareAPI(ctx, t, env, shareCall{
			name: "read the current state version of " + u.name, token: "", method: http.MethodGet,
			path: "/api/v2/workspaces/" + u.id + "/current-state-version", body: "", want: http.StatusOK,
		})

		var one struct {
			Data clientEncryptedResource `json:"data"`
		}

		if err := json.Unmarshal([]byte(current), &one); err != nil {
			t.Fatalf("decode the current state version of %s: %v", u.name, err)
		}

		one.Data.check(t, "the current state version of "+u.name, u.want)

		query := url.Values{}
		query.Set("filter[organization][name]", e2e.Namespace)
		query.Set("filter[workspace][name]", u.name)

		list := shareAPI(ctx, t, env, shareCall{
			name: "list the state versions of " + u.name, token: "", method: http.MethodGet,
			path: "/api/v2/state-versions?" + query.Encode(), body: "", want: http.StatusOK,
		})

		var many struct {
			Data []clientEncryptedResource `json:"data"`
		}

		if err := json.Unmarshal([]byte(list), &many); err != nil {
			t.Fatalf("decode the state versions of %s: %v", u.name, err)
		}

		if len(many.Data) == 0 {
			t.Fatalf("the list of state versions of %s is empty", u.name)
		}

		for _, sv := range many.Data {
			sv.check(t, "a listed state version of "+u.name, u.want)
		}
	}
}

// clientEncryptedResource is a state version resource with its raw
// attributes.
type clientEncryptedResource struct {
	ID         string                     `json:"id"`
	Attributes map[string]json.RawMessage `json:"attributes"`
}

// check fails the test when the raw client-encrypted attribute of the
// resource is not want: "true", "false", or missing.
func (r clientEncryptedResource) check(t *testing.T, what, want string) {
	t.Helper()

	raw, ok := r.Attributes["client-encrypted"]
	if !ok {
		t.Fatalf("%s (%s) has no client-encrypted attribute", what, r.ID)
	}

	if string(raw) != want {
		t.Fatalf("%s (%s): client-encrypted = %s, want %s", what, r.ID, raw, want)
	}
}
