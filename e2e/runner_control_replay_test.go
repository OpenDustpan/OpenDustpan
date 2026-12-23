//go:build e2e

package e2e_test

import (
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
