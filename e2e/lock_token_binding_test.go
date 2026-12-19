//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// bindingNamespace and bindingWorkspace name the unit of the lock binding
// test.
const (
	bindingNamespace = "lock-binding"
	bindingWorkspace = "web"
)

// TestLockBindsTheTokenThatTookIt proves with the real OpenTofu CLI that a
// workspace lock binds to the access token that took it. One person has two
// personal access tokens. Token A takes the lock through the TFE-compatible
// API. OpenTofu with token B of the same person runs an apply with no lock of
// its own: the state write gets 409, OpenTofu shows the error of a locked
// workspace, the audit log holds a denied unit:write entry, and the state
// does not change. Token A then releases the lock, and the apply of token B
// goes on.
func TestLockBindsTheTokenThatTookIt(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	tofuVersion := e2e.OpenTofu().Single()
	if tofuVersion == "" {
		t.Fatal("the OpenTofu tool needs at least one version in its matrix")
	}

	tofuCLI, err := fetcher.Install(installCtx, e2e.OpenTofu(), tofuVersion)
	if err != nil {
		t.Fatalf("install %s %s: %v", e2e.OpenTofu().Name, tofuVersion, err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()

			if db == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			runLockBindingOnStore(t, tofuCLI, db)
		})
	}
}

// runLockBindingOnStore runs the lock binding steps on one store.
func runLockBindingOnStore(t *testing.T, tofuCLI e2e.Install, store e2e.Store) {
	t.Helper()

	ctx := t.Context()
	env := e2e.NewEnvWithSignIn(ctx, t, tofuCLI, store)

	checkReady(ctx, t, env)

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces", `{"name":"` + bindingNamespace + `"}`, http.StatusCreated,
	}, nil)

	var person e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		`{"subject":"` + e2e.SignInSubject("lock-binder@example.com") + `","kind":"person"}`, http.StatusCreated,
	}, &person)

	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + bindingNamespace + "/grants",
		`{"subject":"principal:` + person.ID + `","role":"maintainer"}`, http.StatusCreated,
	}, nil)

	tokenA := env.PersonalToken(ctx, t, person.ID, "lock-binding-a").Secret
	tokenB := env.PersonalToken(ctx, t, person.ID, "lock-binding-b").Secret

	runA := bindingRun{env: env, cli: tofuCLI, dir: bindingDir(t, env, tokenA, "a")}
	runB := bindingRun{env: env, cli: tofuCLI, dir: bindingDir(t, env, tokenB, "b")}

	runA.ok(t, "token A: init", "init", "-input=false", "-no-color")
	runA.ok(t, "token A: apply", "apply", "-auto-approve", "-input=false", "-no-color")
	runB.ok(t, "token B: init", "init", "-input=false", "-no-color")

	lockPath := "/api/v2/workspaces/" + runA.workspaceID(t, tokenA) + "/actions/"

	runA.post(t, tokenA, lockPath+"lock", `{"reason":"held by token A"}`, http.StatusOK)

	refused := runB.fail(t, "token B: apply under the lock of token A",
		"apply", "-auto-approve", "-input=false", "-no-color", "-lock=false")

	words := strings.Join(strings.Fields(strings.ReplaceAll(refused.Stdout+refused.Stderr, "│", " ")), " ")

	t.Logf("OpenTofu output of the refused apply: %s", words)

	for _, want := range []string{"Failed to save state", "conflict", "is locked by User"} {
		if !strings.Contains(words, want) {
			t.Fatalf("the output of the refused apply lacks %q: %s", want, words)
		}
	}

	checkBindingAudit(ctx, t, env)

	runB.post(t, tokenB, lockPath+"unlock", "", http.StatusConflict)
	runA.post(t, tokenA, lockPath+"unlock", "", http.StatusOK)

	runB.ok(t, "token B: apply after the release", "apply", "-auto-approve", "-input=false", "-no-color")
}

// bindingDir returns an OpenTofu directory of the workspace with token. The
// configuration of each token has its own output, so the apply of each
// token changes the state and writes a state version.
func bindingDir(t *testing.T, env *e2e.Env, token, name string) string {
	t.Helper()

	dir := env.TofuDirWithToken(t, token)
	config := tofuConfigOf(env, bindingNamespace, bindingWorkspace) +
		fmt.Sprintf("\noutput \"writer\" {\n  value = %q\n}\n", name)

	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(config), 0o600); err != nil {
		t.Fatalf("write the configuration of token %s: %v", name, err)
	}

	return dir
}

// bindingRun runs OpenTofu in the directory of one token, and calls the
// TFE-compatible API.
type bindingRun struct {
	env *e2e.Env
	cli e2e.Install
	dir string
}

// run runs OpenTofu with args and returns the result.
func (b bindingRun) run(t *testing.T, name string, args ...string) e2e.Result {
	t.Helper()

	res, err := b.env.RunTofuIn(t.Context(), b.cli, b.dir, args...)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}

	return res
}

// ok runs OpenTofu with args and fails t when it exits non-zero.
func (b bindingRun) ok(t *testing.T, name string, args ...string) {
	t.Helper()

	if res := b.run(t, name, args...); res.ExitCode != 0 {
		t.Fatalf("%s exits %d, want 0:\n%s\n%s", name, res.ExitCode, res.Stdout, res.Stderr)
	}
}

// fail runs OpenTofu with args and fails t when it exits zero.
func (b bindingRun) fail(t *testing.T, name string, args ...string) e2e.Result {
	t.Helper()

	res := b.run(t, name, args...)
	if res.ExitCode == 0 {
		t.Fatalf("%s exits 0, want a failure:\n%s\n%s", name, res.Stdout, res.Stderr)
	}

	return res
}

// bindingWorkspaceDoc is the part of the workspace document that the test
// reads.
type bindingWorkspaceDoc struct {
	Data bindingWorkspaceData `json:"data"`
}

// bindingWorkspaceData holds the ID of the workspace.
type bindingWorkspaceData struct {
	ID string `json:"id"`
}

// workspaceID reads the ID of the workspace through the TFE-compatible API.
func (b bindingRun) workspaceID(t *testing.T, token string) string {
	t.Helper()

	status, body, err := b.env.TFEStatus(t.Context(), token, http.MethodGet,
		"/api/v2/organizations/"+bindingNamespace+"/workspaces/"+bindingWorkspace, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read the workspace = %d, %v (%s); want 200", status, err, body)
	}

	var doc bindingWorkspaceDoc

	if decodeErr := json.Unmarshal([]byte(body), &doc); decodeErr != nil || doc.Data.ID == "" {
		t.Fatalf("decode the workspace %s: %v", body, decodeErr)
	}

	return doc.Data.ID
}

// post sends one POST of the TFE-compatible API with token and checks the
// status.
func (b bindingRun) post(t *testing.T, token, path, body string, want int) {
	t.Helper()

	status, answer, err := b.env.TFEStatus(t.Context(), token, http.MethodPost, path, body)
	if err != nil || status != want {
		t.Fatalf("POST %s = %d, %v (%s); want %d", path, status, err, answer, want)
	}
}

// bindingTrail is the part of the audit list that the test reads.
type bindingTrail struct {
	Entries []bindingEntry `json:"entries"`
}

// bindingEntry is one entry of the audit list.
type bindingEntry struct {
	Action  string `json:"action"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

// checkBindingAudit checks that the audit log of the namespace holds the
// denied unit:write entry of the refused state version.
func checkBindingAudit(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	var trail bindingTrail

	principalCall(ctx, t, env, principalStep{
		http.MethodGet, "/api/audit/entries?organization=" + bindingNamespace, "", http.StatusOK,
	}, &trail)

	for _, e := range trail.Entries {
		if e.Action == "unit:write" && e.Outcome == "denied" &&
			strings.HasPrefix(e.Reason, "the lock was taken with another token or job") &&
			strings.HasSuffix(e.Reason, "/state-versions") {
			return
		}
	}

	t.Fatalf("the audit log holds no denied unit:write entry of the lock binding: %+v", trail.Entries)
}
