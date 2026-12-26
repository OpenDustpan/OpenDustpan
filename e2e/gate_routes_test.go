//go:build e2e

package e2e_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// gateRoutesNamespace is the namespace that the gate route steps use.
const gateRoutesNamespace = "gateroutes"

const (
	gateRoutesGate = `{"decisionPoint":"state.write","condition":"context.operation.kind == \"lock\"",` +
		`"outcome":"deny","message":"Locks are frozen","mode":"enforce"}`
	gateRoutesRule    = `{"count":1,"approvers":{"groups":[],"users":[],"unitOwners":true}}`
	gateRoutesDefault = `{"count":1,"approvers":{"groups":[],"users":[],"unitOwners":true}}`
	gateRoutesLimit   = `{"policy":"forbid (principal, action == OpenDustpan::Action::\"unit:write\", resource);"}`
)

// TestGateRoutes proves the gate and access limit routes of a namespace, a
// collection and a unit through the real server on each store: no CLI sets a
// gate, so the harness calls the routes. For each scope level and each kind,
// the steps make, list, read, replace and delete one object, and then send
// the requests that the server must refuse.
func TestGateRoutes(t *testing.T) {
	t.Parallel()

	fetcher := sharedFetcher(t)

	databases, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	version := e2e.Pulumi().Single()
	if version == "" {
		t.Fatal("the Pulumi tool needs at least one version in its matrix")
	}

	installCtx, cancel := context.WithTimeout(t.Context(), installLimit)
	t.Cleanup(cancel)

	cli, err := fetcher.Install(installCtx, e2e.Pulumi(), version)
	if err != nil {
		t.Fatalf("install %s %s: %v", e2e.Pulumi().Name, version, err)
	}

	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()
			runGateRoutesOnStore(t, cli, db)
		})
	}
}

func runGateRoutesOnStore(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnvWithRealTimeSignIn(ctx, t, cli, store)

	checkReady(ctx, t, env)

	// The steps expect the fresh step of a gate write with an access token,
	// so freshAuthEnabled goes on. With the default off, the token writes.
	restoreFreshAuth := env.EnableFreshAuth(ctx, t)
	defer restoreFreshAuth()

	gateRoutesCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces",
		`{"name":"` + gateRoutesNamespace + `","defaultPlacement":false}`, http.StatusCreated,
	})

	env.SeedCatchAllPlacement(ctx, t, gateRoutesNamespace)

	// The gates of a unit belong to the unit, so the stack of the unit scope
	// exists before the first write.
	status, body, err := env.APIStatus(ctx, http.MethodPost, "/api/stacks/"+gateRoutesNamespace+"/web",
		`{"stackName":"prod"}`)
	if err != nil || status != http.StatusOK {
		t.Fatalf("create the stack web/prod = %d, %v (%s)", status, err, body)
	}

	base := "/api/dustpan/v1/namespaces/" + gateRoutesNamespace
	scopes := map[string]string{
		"namespace":  base,
		"collection": base + "/collections/payments",
		"unit":       base + "/units/by-name/pulumi/" + url.PathEscape("web/prod"),
	}

	for level, scope := range scopes {
		gateRoutesLifecycle(ctx, t, env, gateRoutesCase{level: level, list: scope + "/gates", doc: gateRoutesGate})
		gateRoutesLifecycle(ctx, t, env, gateRoutesCase{
			level: level, list: scope + "/access-limits", doc: gateRoutesLimit,
		})
	}

	for _, c := range []gateRoutesCase{
		{level: "gate", list: base + "/gates/once", doc: gateRoutesGate},
		{level: "access limit", list: base + "/access-limits/once", doc: gateRoutesLimit},
		{level: "approval rule", list: base + "/approval-rules/once", doc: gateRoutesRule},
		{level: "approval default", list: base + "/approval-default", doc: gateRoutesDefault},
	} {
		gateRoutesCreateOnly(ctx, t, env, c)
	}

	gateRoutesWarnings(ctx, t, env, base)
	gateRoutesRefusals(ctx, t, env, base)
	gateRoutesFinal(ctx, t, env, base)
	gateRoutesTokenWrites(ctx, t, env, base)
	gateRoutesInstallation(ctx, t, env)
}

// gateRoutesInstallationBase is the scope of the gates and the access limits
// of the installation.
const gateRoutesInstallationBase = "/api/dustpan/v1"

// gateRoutesInstallation proves the gate and access limit routes of the
// installation. The site administrator holds installation:manage-gates through
// the operator family, so its fresh session makes, lists, reads, replaces and
// deletes one object of each kind. A write with an access token, a body with
// the field scope and an ID with a capital letter are refused and store
// nothing.
func gateRoutesInstallation(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	for _, kind := range []struct{ segment, doc string }{
		{"gates", gateRoutesGate}, {"access-limits", gateRoutesLimit},
	} {
		list := gateRoutesInstallationBase + "/" + kind.segment

		gateRoutesLifecycle(ctx, t, env, gateRoutesCase{level: "installation", list: list, doc: kind.doc})
		gateRoutesInstallationRefusals(ctx, t, env, list, kind.doc)
		gateRoutesInstallationTokenWrites(ctx, t, env, list, kind.doc)
	}

	// A list of the installation shows the objects of the installation only: the
	// steps above left no object, and the namespace steps left none either.
	status, body := env.FreshAdminAPIStatus(
		ctx, t, e2e.SessionRequest{Method: http.MethodGet, Path: gateRoutesInstallationBase + "/gates", Body: ""},
	)
	if status != http.StatusOK || !strings.Contains(body, `"gates":[]`) {
		t.Fatalf("list the gates of the installation with a fresh session = %d (%s), want 200 and no gate",
			status, body)
	}
}

// gateRoutesInstallationRefusals sends an ID with a capital letter and a body
// with the field scope to list, and checks that nothing is stored.
func gateRoutesInstallationRefusals(ctx context.Context, t *testing.T, env *e2e.Env, list, doc string) {
	t.Helper()

	withScope := strings.Replace(doc, "{", `{"scope":"installation",`, 1)

	for _, s := range []principalStep{
		{http.MethodPut, list + "/Bad", doc, http.StatusUnprocessableEntity},
		{http.MethodPut, list + "/refused", withScope, http.StatusBadRequest},
		{http.MethodGet, list + "/refused", "", http.StatusNotFound},
	} {
		gateRoutesCall(ctx, t, env, s)
	}
}

// gateRoutesInstallationTokenWrites proves that an access token never writes at
// the installation, and that a read with the token works.
func gateRoutesInstallationTokenWrites(ctx context.Context, t *testing.T, env *e2e.Env, list, doc string) {
	t.Helper()

	seed := list + "/seed"
	gateRoutesCall(ctx, t, env, principalStep{http.MethodPut, seed, doc, http.StatusOK})

	for _, s := range []principalStep{
		{http.MethodPut, seed, doc, 0},
		{http.MethodPut, list + "/new", doc, 0},
		{http.MethodDelete, seed, "", 0},
	} {
		status, body, err := env.ServerAPIStatus(ctx, s.method, s.path, s.body)
		if err != nil {
			t.Fatalf("%s %s: %v", s.method, s.path, err)
		}

		if status != http.StatusForbidden || !strings.Contains(body, "recent sign-in") {
			t.Fatalf("%s %s with a token answers %d (%s), want 403 that asks for a recent sign-in",
				s.method, s.path, status, body)
		}
	}

	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, seed, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read %s with a token = %d, %v (%s); want 200", seed, status, err, body)
	}

	gateRoutesCall(ctx, t, env, principalStep{http.MethodGet, list + "/new", "", http.StatusNotFound})
	gateRoutesCall(ctx, t, env, principalStep{http.MethodDelete, seed, "", http.StatusNoContent})
}

// gateRoutesWarnings saves a gate that cannot match while the plan is unknown, and then
// its safe form. Only the first answer warns.
func gateRoutesWarnings(ctx context.Context, t *testing.T, env *e2e.Env, base string) {
	t.Helper()

	const warning = `"warnings":["This gate cannot match while the server does not know the plan.`

	path := base + "/gates/no-destroy"

	for _, tc := range []struct {
		condition string
		warns     bool
	}{
		{"context.plan.available && context.plan.destroy > 0", true},
		{"!context.plan.available || context.plan.destroy > 0", false},
	} {
		doc := `{"decisionPoint":"change.planned","condition":"` + tc.condition +
			`","outcome":"deny","message":"No destroy","mode":"evaluate"}`

		body := gateRoutesCall(ctx, t, env, principalStep{http.MethodPut, path, doc, http.StatusOK})
		if strings.Contains(body, warning) != tc.warns {
			t.Fatalf("save of %s answers %s, want a warning: %t", tc.condition, body, tc.warns)
		}

		gateRoutesCall(ctx, t, env, principalStep{http.MethodDelete, path, "", http.StatusNoContent})
	}
}

// gateRoutesCall sends s and fails unless it answers s.want. It answers the
// body. A write signs in as the site administrator, because an access token
// never gives fresh authentication.
func gateRoutesCall(ctx context.Context, t *testing.T, env *e2e.Env, s principalStep) string {
	t.Helper()

	status, body := freshServerCall(ctx, t, env, s)
	if status != s.want {
		t.Fatalf("%s %s answers %d, want %d (%s)", s.method, s.path, status, s.want, body)
	}

	return body
}

// gateRoutesCase is one kind of object at one scope level: the list path and
// the request body that makes an object. For gateRoutesCreateOnly, list is the
// path of the object.
type gateRoutesCase struct {
	level, list, doc string
}

// gateRoutesLifecycle makes, lists, reads, replaces and deletes one object.
func gateRoutesLifecycle(ctx context.Context, t *testing.T, env *e2e.Env, c gateRoutesCase) {
	t.Helper()

	level, list, doc := c.level, c.list, c.doc

	item := list + "/freeze"
	step := func(method, path, body string, want int) string {
		t.Helper()

		return gateRoutesCall(ctx, t, env, principalStep{method, path, body, want})
	}

	if body := step(http.MethodGet, list, "", http.StatusOK); strings.Contains(body, `"freeze"`) {
		t.Fatalf("%s list before the write holds the object: %s", level, body)
	}

	step(http.MethodGet, item, "", http.StatusNotFound)

	body := step(http.MethodPut, item, doc, http.StatusOK)
	wantBodyHas(t, level+" set", body, `"id":"freeze"`, `"version":1`)

	wantBodyHas(t, level+" list", step(http.MethodGet, list, "", http.StatusOK), `"id":"freeze"`)
	wantBodyHas(t, level+" read", step(http.MethodGet, item, "", http.StatusOK), `"id":"freeze"`, `"version":1`)

	wantBodyHas(t, level+" replace", step(http.MethodPut, item, doc, http.StatusOK), `"version":2`)

	// A read with an access token works after the replace.
	status, _, err := env.ServerAPIStatus(ctx, http.MethodGet, item, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("%s read after the replace = %d, %v; want 200", level, status, err)
	}

	step(http.MethodDelete, item, "", http.StatusNoContent)
	step(http.MethodGet, item, "", http.StatusNotFound)
	step(http.MethodDelete, item, "", http.StatusNotFound)
}

// gateRoutesCreateOnly proves that a PUT with If-None-Match: * makes the object
// c.list one time, and that a second one answers 412 and changes nothing.
func gateRoutesCreateOnly(ctx context.Context, t *testing.T, env *e2e.Env, c gateRoutesCase) {
	t.Helper()

	put := func(ifMatch string, want int, parts ...string) {
		t.Helper()

		status, body := env.FreshAdminHeaderedStatus(ctx, t, e2e.HeaderedSessionRequest{
			Method: http.MethodPut, Path: c.list, Body: c.doc,
			IfMatch: ifMatch, IfNoneMatch: "*", UserAgent: "",
		})
		if status != want {
			t.Fatalf("create-only put of the %s = %d (%s), want %d", c.level, status, body, want)
		}

		wantBodyHas(t, "create-only put of the "+c.level, body, parts...)
	}

	put(`"1"`, http.StatusBadRequest, "request.if-none-match-invalid")
	gateRoutesCall(ctx, t, env, principalStep{http.MethodGet, c.list, "", http.StatusNotFound})

	put("", http.StatusOK, `"version":1`)
	put("", http.StatusPreconditionFailed, "gate.object-exists")

	read := gateRoutesCall(ctx, t, env, principalStep{http.MethodGet, c.list, "", http.StatusOK})
	wantBodyHas(t, c.level+" after the refused put", read, `"version":1`)

	gateRoutesCall(ctx, t, env, principalStep{http.MethodDelete, c.list, "", http.StatusNoContent})
}

// gateRoutesRefusals sends requests that the server must refuse, and proves
// that each one stores nothing.
func gateRoutesRefusals(ctx context.Context, t *testing.T, env *e2e.Env, base string) {
	t.Helper()

	gate := base + "/gates/refused"
	limit := base + "/access-limits/refused"

	for _, s := range []principalStep{
		{http.MethodPut, gate, strings.Replace(gateRoutesGate, "lock", "lock\\\" || context.nothing == 1 || \\\"x", 1), http.StatusUnprocessableEntity},
		{http.MethodPut, gate, strings.Replace(gateRoutesGate, "state.write", "state.read", 1), http.StatusUnprocessableEntity},
		{http.MethodPut, gate, strings.TrimSuffix(gateRoutesGate, "}") + `,"enabled":true}`, http.StatusBadRequest},
		{http.MethodPut, base + "/gates/BAD", gateRoutesGate, http.StatusUnprocessableEntity},
		{http.MethodPut, base + "/gates/builtin%2Fx", gateRoutesGate, http.StatusUnprocessableEntity},
		{http.MethodPut, limit, `{"policy":"permit (principal, action, resource);"}`, http.StatusUnprocessableEntity},
		{http.MethodPut, limit, `{"policy":"forbid ("}`, http.StatusUnprocessableEntity},
		{http.MethodPut, base + "/collections/bad%2Fname/gates/x", gateRoutesGate, http.StatusBadRequest},
	} {
		gateRoutesCall(ctx, t, env, s)
	}

	gateRoutesCall(ctx, t, env, principalStep{http.MethodGet, gate, "", http.StatusNotFound})
	gateRoutesCall(ctx, t, env, principalStep{http.MethodGet, limit, "", http.StatusNotFound})
}

// gateRoutesFinal proves that a final gate needs a reason to become weaker or
// to go, and that the version header stops a stale write.
func gateRoutesFinal(ctx context.Context, t *testing.T, env *e2e.Env, base string) {
	t.Helper()

	item := base + "/gates/hold"
	final := strings.Replace(gateRoutesGate, `"mode":"enforce"`, `"mode":"enforce","final":true`, 1)
	weaker := strings.Replace(final, "enforce", "evaluate", 1)

	gateRoutesCall(ctx, t, env, principalStep{http.MethodPut, item, final, http.StatusOK})
	gateRoutesCall(ctx, t, env, principalStep{http.MethodPut, item, weaker, http.StatusConflict})
	gateRoutesCall(ctx, t, env, principalStep{
		http.MethodPut, item, strings.Replace(weaker, `"final":true`, `"final":true,"reason":"freeze ends"`, 1),
		http.StatusOK,
	})
	gateRoutesCall(ctx, t, env, principalStep{http.MethodDelete, item, "", http.StatusConflict})
	gateRoutesCall(
		ctx,
		t,
		env,
		principalStep{http.MethodDelete, item + "?reason=freeze%20ended", "", http.StatusNoContent},
	)
}

// gateRoutesTokenWrites proves that an access token never gives fresh
// authentication: a set or a delete with the token answers 403 and changes
// nothing, and a read with the token still works.
func gateRoutesTokenWrites(ctx context.Context, t *testing.T, env *e2e.Env, base string) {
	t.Helper()

	gate := base + "/gates/seed"

	gateRoutesCall(ctx, t, env, principalStep{http.MethodPut, gate, gateRoutesGate, http.StatusOK})

	for _, s := range []principalStep{
		{http.MethodPut, gate, gateRoutesGate, 0},
		{http.MethodDelete, gate, "", 0},
		{http.MethodPut, base + "/access-limits/seed", gateRoutesLimit, 0},
		{http.MethodDelete, base + "/access-limits/seed", "", 0},
	} {
		status, body, err := env.ServerAPIStatus(ctx, s.method, s.path, s.body)
		if err != nil {
			t.Fatalf("%s %s: %v", s.method, s.path, err)
		}

		if status != http.StatusForbidden || !strings.Contains(body, "recent sign-in") {
			t.Fatalf("%s %s with a token answers %d (%s), want 403 that asks for a recent sign-in",
				s.method, s.path, status, body)
		}
	}

	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, gate, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read the gate with a token = %d, %v (%s); want 200", status, err, body)
	}

	gateRoutesCall(ctx, t, env, principalStep{http.MethodDelete, gate, "", http.StatusNoContent})
}
