//go:build e2e

package e2e_test

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

func TestRunnerControlReplay(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL for PostgreSQL")
			}
			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)
			checkRunnerReplay(t, env)
		})
	}
}

func checkRunnerReplay(t *testing.T, env *e2e.Env) {
	t.Helper()
	ctx := t.Context()
	poolID := makeLoopPool(t, env)
	rn := joinLoopRunner(t, env, newLoopRecorder(t, env), poolID)
	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace
	pool := base + "/runner-pools/" + poolID
	operator := scopeIssuePerson(ctx, t, env, "runner-operator")
	// Keep read access so the refusal isolates the management action.
	var manage e2eGrant
	for _, role := range []string{"viewer", "maintainer"} {
		principalCall(ctx, t, env, principalStep{
			http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + "/grants",
			`{"subject":"principal:` + operator.principal.ID + `","role":"` + role + `"}`, http.StatusCreated,
		}, &manage)
	}

	call := func(action string, status int, replay bool) {
		t.Helper()
		checkControlResponse(t, env, operator.token.Secret, controlRequest{
			path: base + "/runners/" + rn.id + "/" + action, key: "repeat-" + action, status: status, replay: replay,
		})
	}

	call("drain", http.StatusNoContent, false)
	call("drain", http.StatusNoContent, true)
	checkLoopMembers(t, env, pool, loopMember{ID: rn.id, Draining: true})
	call("retire", http.StatusNoContent, false)
	if e2e.UseBinaryServer() {
		env.KillServer(t)
		env.StartServer(ctx, t)
	}
	call("drain", http.StatusNoContent, true)
	call("retire", http.StatusNoContent, true)
	checkLoopMembers(t, env, pool)

	principalCall(ctx, t, env, principalStep{
		http.MethodDelete, "/api/server/grants/" + manage.ID, "", http.StatusNoContent,
	}, nil)
	call("drain", http.StatusForbidden, false)
	call("retire", http.StatusForbidden, false)
	checkLoopMembers(t, env, pool)
}

// TestRunnerPoolReplay sends each write of a pool and of its join tokens two
// times with one key, over HTTP. A restart of the server comes between two
// requests when the server is the binary.
func TestRunnerPoolReplay(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL for PostgreSQL")
			}

			checkPoolWritesReplay(t, e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

func checkPoolWritesReplay(t *testing.T, env *e2e.Env) {
	t.Helper()

	pools := "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools"
	pool := pools + "/replayed"

	create := poolRequest{
		method: http.MethodPost, path: pools, body: `{"name":"replayed","purpose":"jobs"}`, status: http.StatusCreated,
	}
	if created := replayWrite(t, env, create); !strings.Contains(created, `"name":"replayed"`) {
		t.Fatalf("create a pool = %s", created)
	}

	tokens := pool + "/join-tokens"
	id := replayJoinToken(t, env, poolRequest{
		method: http.MethodPost, path: tokens, body: "", status: http.StatusCreated,
	})

	for _, req := range []poolRequest{
		{
			method: http.MethodPost, path: tokens + "/" + id + "/revoke", body: "",
			status: http.StatusNoContent,
		},
		{method: http.MethodPatch, path: pool, body: `{"concurrency":3}`, status: http.StatusOK},
		{method: http.MethodDelete, path: pool, body: "", status: http.StatusNoContent},
	} {
		replayWrite(t, env, req)
	}
}

// replayJoinToken makes a join token two times with one key and returns its ID.
// The second answer holds the ID and not the secret.
func replayJoinToken(t *testing.T, env *e2e.Env, newToken poolRequest) string {
	t.Helper()

	token := struct {
		ID     string `json:"id"`
		Secret string `json:"token"`
	}{ID: "", Secret: ""}

	made := keyedCall(t, env, newToken)
	if err := json.Unmarshal([]byte(made.body), &token); err != nil || made.status != newToken.status ||
		made.replay != "" || token.ID == "" || token.Secret == "" {
		t.Fatalf("create a join token = %d, decode %v", made.status, err)
	}

	if e2e.UseBinaryServer() {
		env.KillServer(t)
		env.StartServer(t.Context(), t)
	}

	again := keyedCall(t, env, newToken)
	if again.status != http.StatusConflict ||
		!strings.Contains(again.body, "request.idempotency-key-replayed-secret") ||
		!strings.Contains(again.body, token.ID) || strings.Contains(again.body, token.Secret) {
		t.Fatalf("create the join token again = %d, want 409 with its ID and no secret", again.status)
	}

	return token.ID
}

// poolRequest is a write of a pool or a join token and the status of its first
// answer.
type poolRequest struct {
	method, path, body string
	status             int
}

// poolResponse is the answer to a request with a key.
type poolResponse struct {
	replay, body string
	status       int
}

// replayWrite sends req two times and returns the body of the first answer,
// which the second one repeats.
func replayWrite(t *testing.T, env *e2e.Env, req poolRequest) string {
	t.Helper()

	first := keyedCall(t, env, req)
	if first.status != req.status || first.replay != "" {
		t.Fatalf("%s %s = %d with replay %q, want %d", req.method, req.path, first.status, first.replay, req.status)
	}

	again := keyedCall(t, env, req)
	if again.status != req.status || again.replay != "true" || again.body != first.body {
		t.Fatalf("%s %s again = %d with replay %q, want the first answer",
			req.method, req.path, again.status, again.replay)
	}

	return first.body
}

// keyedCall sends req as the administrator with one key.
func keyedCall(t *testing.T, env *e2e.Env, want poolRequest) poolResponse {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), want.method, env.URL+want.path, strings.NewReader(want.body))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Authorization", "token "+env.AdminToken())
	req.Header.Set("Idempotency-Key", "pool-replay")
	req.Header.Set("User-Agent", loopAgent)

	resp, err := env.BrowserClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}

	raw, err := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); err != nil || closeErr != nil {
		t.Fatalf("read body: %v, close: %v", err, closeErr)
	}

	return poolResponse{status: resp.StatusCode, replay: resp.Header.Get("Idempotent-Replayed"), body: string(raw)}
}

type controlRequest struct {
	path, key string
	status    int
	replay    bool
}

func checkControlResponse(t *testing.T, env *e2e.Env, token string, want controlRequest) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, env.URL+want.path, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "token "+token)
	req.Header.Set("Idempotency-Key", want.key)
	req.Header.Set("User-Agent", loopAgent)
	resp, err := env.BrowserClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var replay []string
	if want.replay {
		replay = []string{"true"}
	}
	if resp.StatusCode != want.status || !slices.Equal(resp.Header.Values("Idempotent-Replayed"), replay) {
		t.Fatalf("%s status %d, want %d with replay %t", want.key, resp.StatusCode, want.status, want.replay)
	}
	if want.status == http.StatusNoContent && len(body) != 0 {
		t.Fatal("expected an empty control response")
	}
	if want.status == http.StatusForbidden {
		const denied = `{"message":"forbidden: you need the action namespace:manage-runners on this namespace",` +
			`"code":403,"errorCode":"access.denied","errorArgs":{"action":"namespace:manage-runners","objectKind":"namespace"}}`
		if strings.TrimSpace(string(body)) != denied {
			t.Fatal("expected a fresh access denial for namespace:manage-runners")
		}
	}
}
