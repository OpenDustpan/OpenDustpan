//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

const followsBase = "/api/dustpan/v1/namespaces/" + e2e.Namespace

type followsGuide struct {
	env    *e2e.Env
	person e2ePrincipalToken
}

// TestFollowsTriggersGuide uses the permissions in the guide. Only setup and
// the checks for side effects use the administrator account.
func TestFollowsTriggersGuide(t *testing.T) {
	t.Parallel()
	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)
			netID := makeNotifyWorkspace(t, env, "net")
			appID := makeNotifyWorkspace(t, env, "app")
			g := followsGuide{env: env, person: newTriggerPerson(t.Context(), t, env, "ann", "")}
			g.grant(t, "inventory", "/grants", `"namespace:read"`)
			g.grant(t, "source", "/unit-grants?tool=opentofu&unit=net", `"unit:read"`)
			g.grant(t, "target", appGrants, `"unit:read","unit:manage","unit:run-plan"`)

			ids := g.discover(t)
			if ids["net"] != netID || ids["app"] != appID {
				t.Fatal("expected the OpenTofu workspaces net and app")
			}

			route := followsBase + "/units/" + ids["app"] + "/triggers"
			body := `{"kind":"follows","source":{"id":"` + ids["net"] + `"}}`
			g.empty(t, route)
			g.noPool(t, route, body)
			makeGuidePool(t, env)

			saved := g.call(t, http.MethodPost, route, body, http.StatusCreated)
			var doc triggerDoc
			if err := decodeTrigger(&doc)(saved.Body); err != nil {
				t.Fatal(err)
			}
			path := saved.Header.Get("Location")
			if !strings.HasPrefix(doc.ID, "trg-") || path != route+"/"+doc.ID {
				t.Fatal("wrong trigger ID or Location")
			}
			g.check(t, path, doc.ID, ids)

			g.fire(t, path, doc.ID, appID)

			g.check(t, path, doc.ID, ids)
			g.call(t, http.MethodDelete, path, "", http.StatusNoContent)
			g.empty(t, route)
		})
	}
}

// makeGuidePool makes the pool as a second person, with only the permissions and
// the body that the guide names.
func makeGuidePool(t *testing.T, env *e2e.Env) {
	t.Helper()
	helper := followsGuide{env: env, person: newTriggerPerson(t.Context(), t, env, "ben", "")}
	helper.grant(t, "pool-maker", "/grants", `"namespace:read","namespace:manage-runners"`)
	helper.call(
		t, http.MethodPost, followsBase+"/runner-pools", `{"name":"jobs","purpose":"jobs"}`, http.StatusCreated,
	)
}

const appGrants = "/unit-grants?tool=opentofu&unit=app"

func (g *followsGuide) grant(t *testing.T, name, suffix, actions string) string {
	t.Helper()
	var role e2eRole
	var grant e2eGrant
	roleBody := `{"name":"` + name + `","actions":[` + actions + `]}`
	principalCall(t.Context(), t, g.env, principalStep{
		http.MethodPost, "/api/server/roles", roleBody, http.StatusCreated,
	}, &role)

	grantBody := `{"subject":"principal:` + g.person.principal.ID + `","role":"` + role.ID + `"}`
	principalCall(t.Context(), t, g.env, principalStep{
		http.MethodPost, "/api/server/namespaces/" + e2e.Namespace + suffix, grantBody, http.StatusCreated,
	}, &grant)
	return grant.ID
}

func (g *followsGuide) revoke(t *testing.T, id string) {
	t.Helper()
	principalCall(t.Context(), t, g.env, principalStep{
		http.MethodDelete, "/api/server/grants/" + id, "", http.StatusNoContent,
	}, nil)
}

func (g *followsGuide) call(t *testing.T, method, path, body string, want int) e2e.APIResponse {
	t.Helper()
	key := ""
	if strings.HasSuffix(path, "/fire") {
		key = e2e.NewIdempotencyKey()
	}
	resp, err := g.env.ServerAPIStatusKeyed(
		t.Context(),
		e2e.TypedRequest{
			Token:       g.person.token.Secret,
			Method:      method,
			Path:        path,
			Body:        body,
			ContentType: "application/json",
			IfMatch:     "",
		},
		key,
	)
	if err != nil || resp.Status != want {
		t.Fatalf("%s %s got %d want %d", method, path, resp.Status, want)
	}
	return resp
}

func (g *followsGuide) discover(t *testing.T) map[string]string {
	t.Helper()
	resp := g.call(t, http.MethodGet, followsBase+"/units", "", http.StatusOK)
	type workspace struct {
		Tool string `json:"tool"`
		Name string `json:"name"`
		ID   string `json:"unitID"`
	}
	var list struct {
		Units []workspace `json:"units"`
	}
	if err := json.Unmarshal([]byte(resp.Body), &list); err != nil {
		t.Fatal(err)
	}
	ids := make(map[string]string)
	for _, u := range list.Units {
		if u.Tool == "OpenTofu" {
			ids[u.Name] = u.ID
		}
	}
	return ids
}

func (g *followsGuide) empty(t *testing.T, path string) {
	t.Helper()
	resp := g.call(t, http.MethodGet, path, "", http.StatusOK)
	if strings.TrimSpace(resp.Body) != `{"triggers":[]}` {
		t.Fatal("expected an empty trigger list")
	}
}

func (g *followsGuide) noPool(t *testing.T, path, body string) {
	t.Helper()
	resp := g.call(t, http.MethodPost, path, body, http.StatusConflict)
	check := inDoc(
		`"errorCode":"runner.pool-required"`,
		`"feature":"run-triggers"`,
		`"purpose":"jobs"`,
		"POST /api/dustpan/v1/namespaces/{namespace}/runner-pools",
	)
	if err := check(resp.Body); err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("Location") != "" {
		t.Fatal("refusal returned Location")
	}
	g.empty(t, path)

	var jobs struct {
		Jobs []jobDoc `json:"jobs"`
	}
	principalCall(t.Context(), t, g.env, principalStep{http.MethodGet, jobsRoute, "", http.StatusOK}, &jobs)
	if jobs.Jobs == nil || len(jobs.Jobs) != 0 {
		t.Fatal("expected an empty job list")
	}

	entries := readAuditEntries(t.Context(), t, g.env, e2e.Namespace)
	count := 0
	for i := range entries {
		entry := &entries[i]
		if entry.Action != "unit:manage" {
			continue
		}
		count++
		const reason = "runner.pool-required on POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers"
		if entry.Subject != g.person.principal.Subject || entry.Object != "opentofu:acme/app" ||
			entry.Outcome != "denied" || entry.Reason != reason {
			t.Fatal("wrong audit scope or reason for missing pool")
		}
	}
	if count != 1 {
		t.Fatalf("got %d unit:manage audit entries, want 1", count)
	}
}

func (g *followsGuide) check(t *testing.T, path, id string, ids map[string]string) {
	t.Helper()
	resp := g.call(t, http.MethodGet, path, "", http.StatusOK)
	var doc triggerDoc
	if err := decodeTrigger(&doc)(resp.Body); err != nil {
		t.Fatal(err)
	}
	if doc.ID != id || doc.Kind != "follows" || doc.Unit.ID != ids["app"] || doc.Source == nil ||
		doc.Source.ID != ids["net"] {
		t.Fatal("wrong dependency")
	}
	if !doc.Enabled || doc.LastSaver != e2e.SignInSubject("ann@example.com") ||
		!strings.Contains(resp.Body, `"needsNewSave":false`) ||
		strings.Contains(resp.Body, `"runAsPrincipal"`) {
		t.Fatal("wrong trigger identity or state")
	}
}

func (g *followsGuide) fire(t *testing.T, path, id, appID string) {
	t.Helper()
	const body = `{"location":{"repository":"acme/infra","ref":"main","directory":"app"}}`
	manual := g.grant(t, "manual", appGrants, `"unit:define-steps"`)
	resp := g.call(t, http.MethodPost, path+"/fire", body, http.StatusCreated)
	g.revoke(t, manual)
	var result fireDoc
	if err := json.Unmarshal([]byte(resp.Body), &result); err != nil {
		t.Fatal(err)
	}

	location := resp.Header.Get("Location")
	if result.Job.ID == "" || location != followsBase+"/jobs/"+result.Job.ID {
		t.Fatal("wrong job ID or Location")
	}

	read := g.grant(t, "result", appGrants, `"job:read"`)
	job := g.call(t, http.MethodGet, location, "", http.StatusOK)
	g.revoke(t, read)
	var plan jobDoc
	if err := json.Unmarshal([]byte(job.Body), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.ID != result.Job.ID || plan.Unit.ID != appID || plan.Operation != "plan" || plan.State != "dispatched" {
		t.Fatalf("expected a dispatched plan for app, got state %q", plan.State)
	}
	check := inDoc(`"source":"api"`, `"trigger":{"id":"`+id+`"`)
	if err := check(job.Body); err != nil {
		t.Fatal(err)
	}
}
