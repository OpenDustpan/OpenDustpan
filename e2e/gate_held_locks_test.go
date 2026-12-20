//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// heldLocksGatePath is the route of the gate of the held lock scenario.
const heldLocksGatePath = "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/gates/held-freeze"

// heldLocksGateDoc is a gate at state.write in evaluate mode, so that it
// changes no later step. heldLocksGateAcceptDoc is the same gate in a save
// that accepts the held locks.
const (
	heldLocksGateDoc = `{"decisionPoint":"state.write","condition":"context.operation.kind == \"lock\"",` +
		`"outcome":"deny","message":"Locks are frozen","mode":"evaluate"}`
	heldLocksGateAcceptDoc = `{"decisionPoint":"state.write","condition":"context.operation.kind == \"lock\"",` +
		`"outcome":"deny","message":"Locks are frozen","mode":"evaluate","acceptHeldLocks":true}`
)

// TestGateSaveWithHeldLocks drives the held lock rule of a gate save: the
// real OpenTofu CLI writes state through the HTTP backend, a client then holds
// the lock of the workspace, and the save of a gate at state.write answers 409
// with the held lock. The save with acceptHeldLocks stores the gate. After the
// unlock, a save needs no flag. It runs on every store for the first OpenTofu
// version of the matrix.
func TestGateSaveWithHeldLocks(t *testing.T) {
	t.Parallel()

	if runtime.GOOS != "linux" {
		t.Skipf("the OpenTofu suite needs Linux, not %s", runtime.GOOS)
	}

	tool := e2e.OpenTofu()

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	versions := tool.Versions()
	if len(versions) == 0 {
		t.Fatalf("the matrix holds no %s version", tool.Name)
	}

	cli, err := sharedFetcher(t).Install(installCtx, tool, versions[0])
	if err != nil {
		t.Fatalf("install %s: %v", tool.Name, err)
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

			runGateSaveWithHeldLocks(t, cli, db)
		})
	}
}

// runGateSaveWithHeldLocks runs the held lock scenario on one store.
func runGateSaveWithHeldLocks(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	env := e2e.NewEnvWithSignIn(t.Context(), t, cli, store)
	ctx := t.Context()

	path := "/tofu/state/" + e2e.Namespace + "/" + e2e.Workspace
	writeTofuHTTPConfig(t, env.ProjectDir(), env.URL+path)

	backendEnv := []string{"TF_HTTP_USERNAME=dustpan", "TF_HTTP_PASSWORD=" + env.TokenA()}

	env.Step(ctx, t, e2e.StepSpec{
		Check: checkTofuHTTPInit(), Name: "init", Args: []string{"init", "-input=false", "-no-color"},
		Env: backendEnv, Stdin: "", Fail: false, Redact: false,
	})

	env.Step(ctx, t, e2e.StepSpec{
		Check:  checkTofuHTTPApply(),
		Name:   "apply",
		Args:   []string{"apply", "-input=false", "-auto-approve", "-no-color"},
		Env:    backendEnv,
		Stdin:  "",
		Fail:   false,
		Redact: false,
	})

	lock := tofuHTTPLockInfo()

	status, body, err := env.TFEStatusA(ctx, "LOCK", path, lock)
	if err != nil || status != http.StatusOK {
		t.Fatalf("LOCK: status %d, body %q, err %v", status, body, err)
	}

	status, answer := env.FreshAdminAPIStatus(ctx, t, e2e.SessionRequest{
		Method: http.MethodPut, Path: heldLocksGatePath, Body: heldLocksGateDoc,
	})
	if status != http.StatusConflict {
		t.Fatalf("save while the lock is held: status %d, body %s, want 409", status, answer)
	}

	checkHeldLocksAnswer(t, answer)

	status, answer = env.FreshAdminAPIStatus(ctx, t, e2e.SessionRequest{
		Method: http.MethodPut, Path: heldLocksGatePath, Body: heldLocksGateAcceptDoc,
	})
	if status != http.StatusOK {
		t.Fatalf("save that accepts the held lock: status %d, body %s, want 200", status, answer)
	}

	status, body, err = env.TFEStatusA(ctx, "UNLOCK", path, lock)
	if err != nil || status != http.StatusOK {
		t.Fatalf("UNLOCK: status %d, body %q, err %v", status, body, err)
	}

	status, answer = env.FreshAdminAPIStatus(ctx, t, e2e.SessionRequest{
		Method: http.MethodPut, Path: heldLocksGatePath, Body: heldLocksGateDoc,
	})
	if status != http.StatusOK {
		t.Fatalf("save after the unlock: status %d, body %s, want 200", status, answer)
	}
}

// heldLocksLock is one held lock of the refusal gate.held-locks.
type heldLocksLock struct {
	Tool   string `json:"tool"`
	Name   string `json:"name"`
	Holder string `json:"holder"`
	Since  string `json:"since"`
}

// heldLocksRefusal is the part of the refusal gate.held-locks that the
// scenario reads.
type heldLocksRefusal struct {
	ErrorCode string          `json:"errorCode"`
	HeldLocks []heldLocksLock `json:"heldLocks"`
}

// checkHeldLocksAnswer fails unless answer is the refusal gate.held-locks
// that names the workspace of the scenario and the time of its lock.
func checkHeldLocksAnswer(t *testing.T, answer string) {
	t.Helper()

	var got heldLocksRefusal

	if err := json.Unmarshal([]byte(answer), &got); err != nil {
		t.Fatalf("decode the refusal %s: %v", answer, err)
	}

	if got.ErrorCode != "gate.held-locks" || len(got.HeldLocks) != 1 {
		t.Fatalf("refusal = %s, want the code gate.held-locks and one held lock", answer)
	}

	held := got.HeldLocks[0]
	if held.Tool != "opentofu" || held.Name != e2e.Workspace || held.Holder == "" ||
		!strings.HasPrefix(held.Since, "20") {
		t.Fatalf("held lock = %+v, want the lock of the workspace %s with its holder and time", held, e2e.Workspace)
	}
}
