package dustpan_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/store/sqlite"
	"opendustpan.org/opendustpan/pkg/dustpan"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
	"opendustpan.org/opendustpan/pkg/setting/settingtest"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// grantsSpy allows every action, as the grants of an administrator do, and
// counts its answers.
type grantsSpy struct{ allowed atomic.Int64 }

func (g *grantsSpy) Authorize(context.Context, identity.Principal, identity.Action, identity.Object) error {
	g.allowed.Add(1)

	return nil
}

func (*grantsSpy) ListObjects(context.Context, identity.Principal, identity.Action) (identity.Scope, error) {
	return identity.Every(), nil
}

// limitSpy is the store of the server. It counts the questions whether an
// access limit exists: each check of the limits asks once while a limit exists.
type limitSpy struct {
	*sqlite.Store

	asked atomic.Int64
}

func (s *limitSpy) HasAccessLimits(ctx context.Context) (bool, error) {
	s.asked.Add(1)

	return s.Store.HasAccessLimits(ctx)
}

// limitedRoutes is a server with every module, one stack, one workspace with a
// state version, one collection, and one limit of the installation.
type limitedRoutes struct {
	handler http.Handler
	srv     *dustpan.Server
	grants  *grantsSpy
	limits  *limitSpy
	store   *sqlite.Store
	// values holds the value of each wildcard that names a seeded object.
	values *strings.Replacer
}

// forbidPeople forbids every action of a person, and forbidServices no action of
// the administrator that the tests send.
const (
	forbidPeople   = `forbid (principal, action, resource) when { context.principal.kind == "person" };`
	forbidServices = `forbid (principal, action, resource) when { context.principal.kind == "service" };`
)

func newLimitedRoutes(t *testing.T, policy string) limitedRoutes {
	t.Helper()

	p := newPorts(t)
	grants, limits := &grantsSpy{allowed: atomic.Int64{}}, &limitSpy{Store: p.st, asked: atomic.Int64{}}

	opts := append(fullServerOptions(t, p.st, p.blobs, p.authn), moduleOptions(t, p.st)...)
	opts = append(
		opts,
		dustpan.WithSettings(
			p.st.SettingStore(),
			append(settingtest.Declarations(), session.SettingDeclarations()...),
			nil,
		),
		dustpan.WithLDAPProvider(describedLDAPProvider()),
		dustpan.WithNamespaceStore(limits),
		dustpan.WithAuthorizer(grants),
	)

	opts = append(opts, signInOptions(t, p.st)...)

	srv, err := dustpan.NewServer(opts...)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	handler := startedHandler(t, srv)
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)

	values := seedRouteObjects(t, fixture{store: p.st, server: ts, srv: srv})

	limit := gate.AccessLimit{
		Scope: gate.InstallationScope(), ID: "no-people", Version: 0,
		Policy: policy,
	}

	var none namespace.Fence

	entry := storetest.ServerChange(time.Unix(0, 0), "limit:no-people")
	if _, err = p.st.AccessLimits().Put(t.Context(), limit, 0, none, entry); err != nil {
		t.Fatalf("put the limit: %v", err)
	}

	return limitedRoutes{handler: handler, srv: srv, grants: grants, limits: limits, store: p.st, values: values}
}

// seedRouteObjects makes the objects that the paths of the routes name.
func seedRouteObjects(t *testing.T, f fixture) *strings.Replacer {
	t.Helper()

	f.createNamespace(t, "acme", installationName)
	seedWebWorkspace(t, f)

	for _, c := range []call{
		{method: http.MethodPost, path: "/api/stacks/acme/web", body: `{"stackName":"prod"}`},
		{method: http.MethodPost, path: "/api/dustpan/v1/namespaces/acme/collections", body: `{"name":"core"}`},
	} {
		if code, body := f.do(t, c.method, c.path, adminToken, c.body); code >= http.StatusBadRequest {
			t.Fatalf("%s %s = %d: %s", c.method, c.path, code, body)
		}
	}

	if code, body := tofuDo(t, f, "LOCK", tofuLockBody); code != http.StatusOK {
		t.Fatalf("LOCK = %d: %s", code, body)
	}

	// probe is the ID of the lock in tofuLockBody.
	path := "/tofu/state/acme/web?ID=probe"
	if code, body := tofuDoPath(t, f, http.MethodPost, path, smallState(1)); code != http.StatusOK {
		t.Fatalf("state write = %d: %s", code, body)
	}

	workspaceID := routeObjectID(t, f, "/api/v2/organizations/acme/workspaces/web")
	version := routeObjectID(t, f, "/api/v2/workspaces/"+workspaceID+"/current-state-version")

	return strings.NewReplacer(
		"/workspaces/{id}", "/workspaces/"+workspaceID, "{workspace_id}", workspaceID, "{unitID}", workspaceID,
		"{unit_id}", workspaceID, "{state_version_id}", version, "{namespace}", "acme", "{organization}", "acme",
		"{project}", "web", "{stack}", "prod", "{collection}", "core", "{tool}", "opentofu",
		"/units/{ref}", "/units/opentofu%3Aacme%2Fweb",
	)
}

// routeObjectID returns the ID of the JSON:API object at path.
func routeObjectID(t *testing.T, f fixture, path string) string {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.server.URL+path, http.NoBody)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Authorization", "Bearer "+adminToken)

	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}

	var doc struct {
		Data map[string]any `json:"data"`
	}

	err = json.NewDecoder(resp.Body).Decode(&doc)
	if closeErr := resp.Body.Close(); closeErr != nil {
		t.Errorf("close body: %v", closeErr)
	}

	id, ok := doc.Data["id"].(string)
	if err != nil || !ok {
		t.Fatalf("GET %s = %d with no ID: %v", path, resp.StatusCode, err)
	}

	return id
}

// routeProbe is what one request to a route did.
type routeProbe struct {
	status         int
	allowed, asked int64
	body           string
}

// send sends one request of the administrator to the route pattern.
func (l limitedRoutes) send(t *testing.T, adapter, pattern string) routeProbe {
	t.Helper()

	method, path, _ := strings.Cut(pattern, " ")
	target := wildcardPattern.ReplaceAllString(l.values.Replace(path), "zz") +
		"?organization=acme&tool=opentofu&unit=" + url.QueryEscape(routeUnit(path)) +
		"&filter%5Borganization%5D%5Bname%5D=acme&filter%5Bworkspace%5D%5Bname%5D=web"

	body, ok := routeBodies()[pattern]
	if !ok {
		body = "{}"
	}

	req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	scheme := "Bearer "
	if adapter == "pulumi" {
		scheme = "token "
	}

	req.Header.Set("Authorization", scheme+adminToken)

	allowed, asked := l.grants.allowed.Load(), l.limits.asked.Load()
	rec := httptest.NewRecorder()
	l.handler.ServeHTTP(rec, req)

	return routeProbe{
		status: rec.Code, allowed: l.grants.allowed.Load() - allowed, asked: l.limits.asked.Load() - asked,
		body: rec.Body.String(),
	}
}

// checkEach fails the test when the grants allowed an action that met no limit.
func (p routeProbe) checkEach(t *testing.T, pattern string) {
	t.Helper()

	if p.asked < p.allowed {
		t.Errorf("%s: the grants allowed %d actions, and the server asked for the limits %d times",
			pattern, p.allowed, p.asked)
	}
}

// check is checkEach, and it also fails the test when the route answered with a
// success.
func (p routeProbe) check(t *testing.T, pattern string) {
	t.Helper()

	p.checkEach(t, pattern)

	if p.status < http.StatusBadRequest {
		t.Errorf("%s = %d under a limit that forbids everything: %s", pattern, p.status, p.body)
	}
}

// routeUnit returns the value of the query parameter unit of a route: the
// routes of one unit under a namespace take its name, and the others its
// reference.
func routeUnit(path string) string {
	if strings.Contains(path, "/namespaces/{namespace}/") {
		return "web"
	}

	return "opentofu:acme/web"
}

// routeBodies holds the body of the routes that check it before the grants.
func routeBodies() map[string]string {
	return map[string]string{
		"POST /api/server/namespaces": `{"name":"globex"}`,
		"POST /api/server/service-tokens": `{"principalID":"prn-01hzzzzzzzzzzzzzzzzzzzzzzz","name":"ci",` +
			`"expiresAt":"2099-01-01T00:00:00Z"}`,
		"POST /api/v2/organizations/{organization}/workspaces": `{"data":{"type":"workspaces","attributes":` +
			`{"name":"new"}}}`,
	}
}

// routesWithNoLimitCheck lists each route that the request of the test does not
// take to a grant check, with the reason. A new route is not on the list, so it
// must check a grant through the authorizer with the limits.
func routesWithNoLimitCheck() map[string]string {
	const (
		startedUpdate = "the token of the update is the credential; the start of the update checked the limits"
		createdUpload = "the signed URL is the credential; the create of the state version checked the limits"
		noObject      = "the route reads its object before the grants, and the test stores no such object"
	)

	update := "/api/stacks/{namespace}/{project}/{stack}/update/{update}/"

	return map[string]string{
		"POST " + update + "renew_lease":                                       startedUpdate,
		"POST " + update + "events/batch":                                      startedUpdate,
		"POST " + update + "complete":                                          startedUpdate,
		"PATCH " + update + "checkpoint":                                       startedUpdate,
		"PATCH " + update + "checkpointverbatim":                               startedUpdate,
		"PATCH " + update + "checkpointdelta":                                  startedUpdate,
		"PATCH " + update + "journalentries":                                   startedUpdate,
		"PUT /api/v2/state-uploads/{id}/{token}":                               createdUpload,
		"PUT /api/v2/json-state-uploads/{id}/{token}":                          createdUpload,
		"DELETE /api/server/grants/{id}":                                       noObject,
		"GET /api/v2/state-version-outputs/{output_id}":                        noObject,
		"POST /api/v2/agent-pools/{id}/authentication-tokens":                  noObject,
		"GET /v1/modules/{namespace}/{name}/{system}/versions":                 noObject,
		"GET /v1/modules/{namespace}/{name}/{system}/{version}/download":       noObject,
		"GET /v1/modules/{namespace}/{name}/{system}/{version}/files/{sha256}": noObject,
		"GET /v1/providers/{namespace}/{type}/versions":                        noObject,
		"GET /v1/providers/{namespace}/{type}/{version}/download/{os}/{arch}":  noObject,
		"GET /v1/providers/{namespace}/{type}/{version}/files/{sha256}":        noObject,
		"GET /v1/mirror/{hostname}/{namespace}/{type}/index.json":              noObject,
		"GET /v1/mirror/{hostname}/{namespace}/{type}/{file}":                  noObject,
	}
}

// TestAccessLimitsHoldOnEveryRoute sends a request of an administrator, whom a
// limit of the installation forbids everything, to every route of the server.
// Each time that the grants allow an action, the server asks for the limits, and
// no route answers with a success.
func TestAccessLimitsHoldOnEveryRoute(t *testing.T) {
	t.Parallel()

	l := newLimitedRoutes(t, forbidPeople)
	unchecked := routesWithNoLimitCheck()
	checked := 0

	for _, source := range l.srv.RouteSources() {
		// A request of the runner protocol needs the credential of a runner before
		// any grant check, and the test has none. So this test does not cover the
		// runner protocol. The protocol asks for the grants of the starter through
		// the authorizer of the settings, which newRunnerHandler gives it.
		if source.Name == "runners" {
			continue
		}

		for _, pattern := range source.Patterns {
			if _, public := publicRoutes[pattern]; public || !strings.Contains(pattern, " ") {
				continue
			}

			got := l.send(t, source.Name, pattern)
			if _, listed := unchecked[pattern]; listed != (got.asked == 0) {
				t.Errorf("%s: %d limit checks, and on the list of the routes with none: %v (%d %s)",
					pattern, got.asked, listed, got.status, got.body)
			}

			delete(unchecked, pattern)
			got.check(t, pattern)

			checked++
		}
	}

	for pattern := range unchecked {
		t.Errorf("%s is on the list, and no adapter serves it", pattern)
	}

	if checked == 0 {
		t.Error("the server lists no route")
	}
}

// adapterRoute is one route pattern and the name of its adapter.
type adapterRoute struct{ adapter, pattern string }

// routesOf returns the routes that need a caller, with one of the methods, which
// are separated by spaces.
func (l limitedRoutes) routesOf(methods string) []adapterRoute {
	var out []adapterRoute

	for _, source := range l.srv.RouteSources() {
		for _, pattern := range source.Patterns {
			method, _, found := strings.Cut(pattern, " ")
			if _, public := publicRoutes[pattern]; public || !found ||
				!slices.Contains(strings.Fields(methods), method) {
				continue
			}

			out = append(out, adapterRoute{adapter: source.Name, pattern: pattern})
		}
	}

	return out
}

// TestAccessLimitsHoldForEachActionOfARoute sends the same requests under a limit
// that forbids the administrator nothing. So a route goes on after its first
// action, and each later action that the grants allow must meet the limits too.
func TestAccessLimitsHoldForEachActionOfARoute(t *testing.T) {
	t.Parallel()

	l := newLimitedRoutes(t, forbidServices)
	later, succeeded := 0, 0

	// The reads come first and the deletes last, so that the objects are there.
	for _, methods := range []string{"GET HEAD", "POST PUT PATCH LOCK UNLOCK", "DELETE"} {
		for _, route := range l.routesOf(methods) {
			got := l.send(t, route.adapter, route.pattern)
			got.checkEach(t, route.pattern)

			if got.allowed > 1 {
				later++
			}

			if got.status < http.StatusBadRequest {
				succeeded++
			}
		}
	}

	// The test says nothing when the requests end at their first action.
	if later == 0 || succeeded == 0 {
		t.Errorf("%d routes asked for a later action and %d succeeded, want some", later, succeeded)
	}

	t.Logf("%d routes asked for a later action, and %d succeeded", later, succeeded)
}

// TestBreakGlassSessionIsOutsideTheAccessLimits proves that a session of a
// break-glass account passes a limit that forbids everything to a person and can
// delete it, and that the session of another person does neither.
func TestBreakGlassSessionIsOutsideTheAccessLimits(t *testing.T) {
	t.Parallel()

	l := newLimitedRoutes(t, forbidPeople)
	at := time.Date(2026, time.October, 13, 12, 0, 0, 0, time.UTC)

	for id, breakGlass := range map[string]bool{"prn-glass": true, "prn-alice": false} {
		person := principal.Principal{
			CreatedAt: at, UpdatedAt: at, DisabledAt: time.Time{}, ID: id, Subject: id[len("prn-"):], DisplayName: id,
			Kind: principal.KindPerson, Source: principal.SourceLocal, Namespace: "", GroupCount: 0,
			BreakGlass: breakGlass,
		}

		entry := storetest.ServerChange(at, principal.Ref(id))
		if err := l.store.CreatePrincipal(t.Context(), person, entry); err != nil {
			t.Fatalf("make %s: %v", id, err)
		}
	}

	reasons := map[string]string{"prn-glass": "the limit locks everyone out", "prn-alice": ""}

	call := func(person, method, path string) int {
		t.Helper()

		req := httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody)
		req.Header.Set("If-Match", `"1"`)

		login := loginWithReason(t, l.store, person, reasons[person], nil)
		req.AddCookie(login.cookie)
		req.Header.Set(dustpanCSRFHeader, login.csrf)
		req.Header.Set("Sec-Fetch-Site", "same-origin")

		rec := httptest.NewRecorder()
		l.handler.ServeHTTP(rec, req)

		return rec.Code
	}

	const (
		grants = "/api/server/namespaces/acme/grants"
		limit  = "/api/dustpan/v1/access-limits/no-people"
	)

	if got := call("prn-alice", http.MethodGet, grants); got != http.StatusForbidden && got != http.StatusNotFound {
		t.Errorf("read by the session of another person = %d, want a refusal", got)
	}

	if got := call("prn-alice", http.MethodDelete, limit); got != http.StatusForbidden {
		t.Errorf("delete of the limit by the session of another person = %d, want 403", got)
	}

	if got := call("prn-glass", http.MethodGet, grants); got != http.StatusOK {
		t.Errorf("read by the session of the break-glass account = %d, want 200", got)
	}

	// This is the way out when a limit leaves nobody who can delete it.
	if got := call("prn-glass", http.MethodDelete, limit); got != http.StatusNoContent {
		t.Errorf("delete of the limit by the session of the break-glass account = %d, want 204", got)
	}

	if got := call("prn-alice", http.MethodGet, grants); got != http.StatusOK {
		t.Errorf("read by the session of another person with no limit = %d, want 200", got)
	}
}
