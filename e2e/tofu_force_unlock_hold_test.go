//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestTofuForceUnlockUnderHold uses two principals so the HTTP backend
// receives a forced unlock rather than the holder's ordinary unlock.
func TestTofuForceUnlockUnderHold(t *testing.T) {
	t.Parallel()

	// Only the Linux CLI trusts the test server through SSL_CERT_FILE.
	if runtime.GOOS != "linux" {
		t.Skipf("the OpenTofu suite needs Linux, got %s", runtime.GOOS)
	}

	tool := e2e.OpenTofu()
	cli := installCLI(t, tool, tool.Single())
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		for _, backend := range []string{"cloud", "http"} {
			t.Run(string(store)+"/"+backend, func(t *testing.T) {
				t.Parallel()

				env := e2e.NewEnv(t.Context(), t, cli, store)
				tofuForceUnlockUnderHold(t, env, backend)
			})
		}
	}
}

func tofuForceUnlockUnderHold(t *testing.T, env *e2e.Env, backend string) {
	t.Helper()

	ctx := t.Context()
	name := e2e.Namespace + "/" + e2e.Workspace
	id := makeNotifyWorkspace(t, env, e2e.Workspace)
	path := forceUnlockPath(id)
	method := http.MethodPost
	lockID := name
	init := step("init", nil, "init", "-input=false", "-no-color")
	if backend == "http" {
		path = "/tofu/state/" + name
		method = "UNLOCK"
		lockID = "e2e-lock-2"
		writeTofuHTTPConfig(t, env.ProjectDir(), env.URL+path)
		init.Env = []string{"TF_HTTP_USERNAME=dustpan", "TF_HTTP_PASSWORD=" + env.TokenA()}
		init.Check = checkTofuHTTPInit()
	}
	env.Step(ctx, t, init)

	setSwitches(t, env, "/api/dustpan/v1/namespaces/"+e2e.Namespace+"/override-switches",
		`{"allowForcedWrites":true,"allowUnlockedWrites":false}`)
	setSwitches(t, env, "/api/v2/workspaces/"+id+"/override-switches",
		`{"allow-forced-writes":true,"allow-unlocked-writes":false}`)

	status, _, err := env.TFEStatusB(ctx, "LOCK", "/tofu/state/"+name, tofuHTTPForceLock)
	if err != nil || status != http.StatusOK {
		t.Fatalf("lock by principal B: status %d, error %v", status, err)
	}

	before := heldToolLock(t, env, id)
	env.OpenUnitHold(t, id, "opentofu")
	command := "opendustpan units release-hold --namespace " + e2e.Namespace + " " + id + " --reason TEXT"
	// OpenTofu replaces the 409 detail on both backends. In particular,
	// "workspace already unlocked" does not mean that the lock is gone.
	// Check the command on the wire and the lock in the workspace.
	unlock := failStep("force-unlock under a hold", outputContains("Failed to unlock state"),
		"force-unlock", "-force", "-no-color", lockID)
	unlock.Env = init.Env
	result := env.Step(ctx, t, unlock)
	if strings.Contains(result.Stdout+result.Stderr, command) {
		t.Log("OpenTofu displayed the release command")
	} else {
		t.Log("OpenTofu omitted the release command")
	}

	if after := heldToolLock(t, env, id); after != before {
		t.Fatalf("lock after force-unlock = %+v, want %+v", after, before)
	}

	entries := env.Recorder.Entries()
	for i := range entries {
		entry := &entries[i]
		if entry.Method == method && entry.Path == path && entry.Status == http.StatusConflict &&
			strings.Contains(entry.ResponseBody, command) {
			return
		}
	}
	t.Fatal("no 409 with the release command for the held workspace")
}

// heldToolLock reads the ID and holder of the state lock.
func heldToolLock(t *testing.T, env *e2e.Env, id string) lockAttributes {
	t.Helper()

	status, body, err := env.TFEStatusA(t.Context(), http.MethodGet, "/api/v2/workspaces/"+id, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read workspace: status %d, error %v", status, err)
	}

	var doc lockDocument
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.Data.Attributes.LockID == "" {
		t.Fatalf("read lock: %v", err)
	}

	return doc.Data.Attributes
}
