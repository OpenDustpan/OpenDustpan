//go:build e2e

package e2e_test

import (
	"fmt"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// roleHolderAgent is the User-Agent of the requests of this file.
const roleHolderAgent = "opendustpan-e2e-role-holder"

// TestRoleHoldersReachBlueprintsAndModelConnection proves with the tokens of
// persons, not with the bootstrap token, that the built-in roles reach the
// blueprint routes and the routes of the model connection, and that the other
// roles do not. No CLI calls these routes.
func TestRoleHoldersReachBlueprintsAndModelConnection(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			skipWithoutStore(t, store)

			roleHolderScenario(t, e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store))
		})
	}
}

// roleHolderScenario runs the steps on one server.
func roleHolderScenario(t *testing.T, env *e2e.Env) {
	t.Helper()

	namespaceGrants := "/api/server/namespaces/" + e2e.Namespace + "/grants"

	admin := roleHolderToken(t, env, "role-admin", namespaceGrants, "admin")
	viewer := roleHolderToken(t, env, "role-viewer", namespaceGrants, "viewer")
	operator := roleHolderToken(t, env, "role-operator", "/api/server/grants", "installation-operator")
	site := roleHolderToken(t, env, "role-site", "/api/server/grants", "site-administrator")

	step := func(name, token, method, path, body string, want int) {
		t.Helper()

		headers := map[string]string{"Content-Type": "application/json"}
		if method == http.MethodPut {
			headers["If-Match"] = `"0"`
		}

		env.APIStepWithHeadersAs(t.Context(), t, token, e2e.APIStepSpec{
			UserAgent: roleHolderAgent, Name: name, Method: method, Path: path, Body: body,
			Want: want, Scheme: "", Check: nil,
		}, headers)
	}

	const (
		itemsPath = "/api/agent/secrets"
		item      = `{"name":"model-key","value":"e2e-model-key"}`
		publish   = `{"draftVersion": 1}`
	)

	draft := pgDraft(makeDatabases(t, env))

	step("the viewer cannot write a draft", viewer, http.MethodPut, pgBase+"/draft", draft, http.StatusForbidden)
	step("the operator sees no blueprint", operator, http.MethodGet, blueprintListPath, "", http.StatusNotFound)
	step("the namespace admin writes a draft", admin, http.MethodPut, pgBase+"/draft", draft, http.StatusOK)
	step("the viewer cannot publish", viewer, http.MethodPost, pgBase+"/versions", publish, http.StatusForbidden)
	step("the namespace admin publishes", admin, http.MethodPost, pgBase+"/versions", publish, http.StatusCreated)
	step("the viewer lists the blueprints", viewer, http.MethodGet, blueprintListPath, "", http.StatusOK)
	step("the viewer reads the version", viewer, http.MethodGet, pgBase+"/versions/1", "", http.StatusOK)
	step("the site administrator reads the version", site, http.MethodGet, pgBase+"/versions/1", "", http.StatusOK)
	step("the viewer cannot retire", viewer, http.MethodPost, pgBase+"/versions/1/retire", "", http.StatusForbidden)
	step("the namespace admin retires", admin, http.MethodPost, pgBase+"/versions/1/retire", "", http.StatusNoContent)

	step("the namespace admin cannot store a model key", admin, http.MethodPost, itemsPath, item, http.StatusForbidden)
	step("the operator stores a model key", operator, http.MethodPost, itemsPath, item, http.StatusCreated)
	step("the site administrator lists the model keys", site, http.MethodGet, itemsPath, "", http.StatusOK)
	step("the viewer cannot list the model keys", viewer, http.MethodGet, itemsPath, "", http.StatusForbidden)
}

// roleHolderToken makes the person name, grants role with a POST to grants, and
// returns a token of the person.
func roleHolderToken(t *testing.T, env *e2e.Env, name, grants, role string) string {
	t.Helper()

	ctx := t.Context()

	var p e2ePrincipal
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/principals",
		fmt.Sprintf(`{"subject":%q,"kind":"person"}`, e2e.SignInSubject(name)), http.StatusCreated,
	}, &p)
	principalCall(ctx, t, env, principalStep{
		http.MethodPost, grants, fmt.Sprintf(`{"subject":"principal:%s","role":%q}`, p.ID, role), http.StatusCreated,
	}, nil)

	return env.PersonalToken(ctx, t, p.ID, name).Secret
}
