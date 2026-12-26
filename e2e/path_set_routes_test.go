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

// pathSetNamespace is the namespace that the path set steps use.
const pathSetNamespace = "pathsets"

const (
	pathSetNetworkDoc = `{"globs":["modules/net/**"]}`
	pathSetDocsDoc    = `{"globs":["docs/**"]}`
	pathSetGateDoc    = `{"decisionPoint":"change.planned",` +
		`"condition":"!context.paths.available || context.paths.touches[\"network\"]",` +
		`"outcome":"deny","message":"The network module is frozen"}`
)

// TestPathSetRoutes proves the path set routes of a namespace, a collection, a
// unit and the installation through the real server on each store: no CLI sets a
// path set, so the harness calls the routes. The steps make, list, read,
// replace and delete one path set at each scope level, and then send the
// requests that the server must refuse.
func TestPathSetRoutes(t *testing.T) {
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
			runPathSetRoutesOnStore(t, cli, db)
		})
	}
}

func runPathSetRoutesOnStore(t *testing.T, cli e2e.Install, store e2e.Store) {
	t.Helper()

	if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
		t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
	}

	ctx := t.Context()
	env := e2e.NewEnvWithRealTimeSignIn(ctx, t, cli, store)

	checkReady(ctx, t, env)

	// The token steps expect the fresh step of a path set write, so
	// freshAuthEnabled goes on. With the default off, the token writes.
	restoreFreshAuth := env.EnableFreshAuth(ctx, t)
	defer restoreFreshAuth()

	gateRoutesCall(ctx, t, env, principalStep{
		http.MethodPost, "/api/server/namespaces",
		`{"name":"` + pathSetNamespace + `","defaultPlacement":false}`, http.StatusCreated,
	})

	env.SeedCatchAllPlacement(ctx, t, pathSetNamespace)

	// The path sets of a unit belong to the unit, so the stack of the unit scope
	// exists before the first write.
	status, body, err := env.APIStatus(ctx, http.MethodPost, "/api/stacks/"+pathSetNamespace+"/web",
		`{"stackName":"prod"}`)
	if err != nil || status != http.StatusOK {
		t.Fatalf("create the stack web/prod = %d, %v (%s)", status, err, body)
	}

	base := "/api/dustpan/v1/namespaces/" + pathSetNamespace

	for level, scope := range map[string]string{
		"namespace":    base,
		"collection":   base + "/collections/payments",
		"unit":         base + "/units/by-name/pulumi/" + url.PathEscape("web/prod"),
		"installation": "/api/dustpan/v1",
	} {
		pathSetLifecycle(ctx, t, env, level, scope+"/path-sets")
		strictCreateOnly(ctx, t, env, strictObject{
			level: level, item: scope + "/path-sets/once", doc: pathSetNetworkDoc, other: pathSetDocsDoc,
			stored: `"modules/net/**"`,
		})
	}

	pathSetRefusals(ctx, t, env, base)
	pathSetReader(ctx, t, env, base)
}

// pathSetStep is one request of a path set step, with its If-Match header and
// the status and the text that its answer must have.
type pathSetStep struct {
	method, path, body, ifMatch string
	want                        int
	text                        string
}

// pathSetCall sends s as the site administrator with a fresh sign-in.
func pathSetCall(ctx context.Context, t *testing.T, env *e2e.Env, s pathSetStep) {
	t.Helper()

	status, body := env.FreshAdminHeaderedStatus(ctx, t, e2e.HeaderedSessionRequest{
		Method: s.method, Path: s.path, Body: s.body, IfMatch: s.ifMatch, IfNoneMatch: "", UserAgent: "",
	})
	if status != s.want || !strings.Contains(body, s.text) {
		t.Fatalf("%s %s with If-Match %s answers %d (%s), want %d with %s",
			s.method, s.path, s.ifMatch, status, body, s.want, s.text)
	}
}

// pathSetLifecycle makes, lists, reads, replaces and deletes one path set. A
// write that does not name the stored version changes nothing.
func pathSetLifecycle(ctx context.Context, t *testing.T, env *e2e.Env, level, list string) {
	t.Helper()

	item := list + "/network"

	for _, s := range []pathSetStep{
		{http.MethodGet, list, "", "", http.StatusOK, `"pathSets":[]`},
		{http.MethodPut, item, pathSetNetworkDoc, "", http.StatusOK, `"version":1`},
		{http.MethodGet, list, "", "", http.StatusOK, `"id":"network"`},
		{http.MethodPut, item, pathSetDocsDoc, "", http.StatusPreconditionRequired, "request.precondition-required"},
		{http.MethodPut, item, pathSetDocsDoc, `"9"`, http.StatusConflict, "gate.version-conflict"},
		{http.MethodDelete, item, "", "", http.StatusPreconditionRequired, "request.precondition-required"},
		{http.MethodGet, item, "", "", http.StatusOK, `"modules/net/**"`},
		{http.MethodPut, item, pathSetDocsDoc, `"1"`, http.StatusOK, `"version":2`},
	} {
		pathSetCall(ctx, t, env, s)
	}

	// An access token reads a path set. With the setting freshAuthEnabled on, it
	// does not write one.
	status, body, err := env.ServerAPIStatus(ctx, http.MethodGet, item, "")
	if err != nil || status != http.StatusOK || !strings.Contains(body, `"docs/**"`) {
		t.Fatalf("%s read with a token = %d, %v (%s), want 200 with the new glob", level, status, err, body)
	}

	status, body, err = env.ServerAPIStatus(ctx, http.MethodPut, list+"/token", pathSetDocsDoc)
	if err != nil || status != http.StatusForbidden || !strings.Contains(body, "mfa.fresh-step-required") {
		t.Fatalf("%s write with a token = %d, %v (%s), want 403 mfa.fresh-step-required", level, status, err, body)
	}

	for _, s := range []pathSetStep{
		{http.MethodDelete, item, "", `"2"`, http.StatusNoContent, ""},
		{http.MethodGet, list, "", "", http.StatusOK, `"pathSets":[]`},
	} {
		pathSetCall(ctx, t, env, s)
	}
}

// strictObject is an object whose replace needs its version. The server makes it
// from doc, and must not replace it with other. A read of it holds stored.
type strictObject struct {
	level, item, doc, other, stored string
}

// strictCreateOnly proves that a put with If-None-Match: * makes the object o one
// time, and that a second one changes nothing.
func strictCreateOnly(ctx context.Context, t *testing.T, env *e2e.Env, o strictObject) {
	t.Helper()

	for _, s := range []struct {
		doc, ifMatch string
		want         int
		text         string
	}{
		{o.doc, `"1"`, http.StatusBadRequest, "request.if-none-match-invalid"},
		{o.doc, "", http.StatusOK, `"version":1`},
		{o.other, "", http.StatusPreconditionFailed, "gate.object-exists"},
	} {
		status, body := env.FreshAdminHeaderedStatus(ctx, t, e2e.HeaderedSessionRequest{
			Method: http.MethodPut, Path: o.item, Body: s.doc, IfMatch: s.ifMatch, IfNoneMatch: "*", UserAgent: "",
		})
		if status != s.want || !strings.Contains(body, s.text) {
			t.Fatalf("%s create-only put of %s with If-Match %s = %d (%s), want %d with %s",
				o.level, o.item, s.ifMatch, status, body, s.want, s.text)
		}
	}

	pathSetCall(ctx, t, env, pathSetStep{http.MethodGet, o.item, "", "", http.StatusOK, o.stored})
	pathSetCall(ctx, t, env, pathSetStep{http.MethodDelete, o.item, "", `"1"`, http.StatusNoContent, ""})
}

// pathSetRefusals sends the writes that the server must refuse, and proves that
// each one stores nothing.
func pathSetRefusals(ctx context.Context, t *testing.T, env *e2e.Env, base string) {
	t.Helper()

	item := base + "/path-sets/refused"
	invalid := http.StatusUnprocessableEntity

	for _, s := range []pathSetStep{
		{http.MethodPut, item, `{"globs":[]}`, "", invalid, "gate.invalid"},
		{http.MethodPut, item, `{"globs":["../secrets/**"]}`, "", invalid, "gate.invalid"},
		{http.MethodPut, item, `{"globs":["a"],"scope":"x"}`, "", http.StatusBadRequest, "request.body-invalid"},
		{http.MethodPut, base + "/path-sets/BAD", pathSetDocsDoc, "", invalid, "gate.invalid"},
		{http.MethodGet, base + "/path-sets", "", "", http.StatusOK, `"pathSets":[]`},
		// A narrower scope cannot take the ID of a path set of its namespace.
		{http.MethodPut, base + "/path-sets/shared", pathSetDocsDoc, "", http.StatusOK, `"version":1`},
		{
			http.MethodPut, base + "/collections/payments/path-sets/shared", pathSetDocsDoc, "",
			invalid, "gate.invalid",
		},
	} {
		pathSetCall(ctx, t, env, s)
	}
}

// pathSetReader proves that a gate reads a stored path set only, and that the
// server keeps a path set that a gate reads.
func pathSetReader(ctx context.Context, t *testing.T, env *e2e.Env, base string) {
	t.Helper()

	set := base + "/path-sets/network"
	reader := base + "/collections/payments/gates/network"
	invalid := http.StatusUnprocessableEntity

	for _, s := range []pathSetStep{
		{http.MethodPut, reader, pathSetGateDoc, "", invalid, "does not resolve"},
		{http.MethodPut, set, pathSetNetworkDoc, "", http.StatusOK, `"version":1`},
		{http.MethodPut, reader, pathSetGateDoc, "", http.StatusOK, `"version":1`},
		{http.MethodDelete, set, "", `"1"`, invalid, "used by"},
		{http.MethodDelete, reader, "", "", http.StatusNoContent, ""},
		{http.MethodDelete, set, "", `"1"`, http.StatusNoContent, ""},
	} {
		pathSetCall(ctx, t, env, s)
	}
}
