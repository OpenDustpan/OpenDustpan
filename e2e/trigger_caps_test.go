//go:build e2e

package e2e_test

import (
	"net/http"
	"strconv"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestTriggerCaps changes the installation settings between saves. Each
// subsequent write must see the committed limits without a server restart.
func TestTriggerCaps(t *testing.T) {
	t.Parallel()
	databases, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}
	for _, db := range databases {
		t.Run(string(db), func(t *testing.T) {
			t.Parallel()
			skipWithoutStore(t, db)
			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), db)
			checkTriggerCaps(t, env)
		})
	}
}

func checkTriggerCaps(t *testing.T, env *e2e.Env) {
	t.Helper()
	ctx := t.Context()
	env.CreateNamespace(ctx, t, refusalNamespace)
	admin := issueRefusalPerson(ctx, t, env, "ann", "admin")
	step := func(name, method, path, body string, want int, check func(string) error) {
		t.Helper()
		env.APIStep(ctx, t, admin.token.Secret, e2e.APIStepSpec{
			UserAgent: triggersAgent,
			Scheme:    "",
			Name:      name,
			Method:    method,
			Path:      path,
			Body:      body,
			Want:      want,
			Check:     check,
		})
	}
	ids := map[string]string{}
	for _, name := range []string{"app", "net", "db"} {
		step("create "+name, http.MethodPost, "/api/v2/organizations/"+refusalNamespace+"/workspaces",
			`{"data":{"type":"workspaces","attributes":{"name":"`+name+`"}}}`, http.StatusCreated, nil)
		ids[name] = unitIDOf(ctx, t, env, admin.token.Secret, name)
	}
	// A trigger save needs a runner pool for jobs in the namespace.
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: triggersAgent, Name: "create the runner pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + refusalNamespace + "/runner-pools",
		Body: `{"name":"ci","purpose":"jobs"}`, Want: http.StatusCreated, Scheme: "token", Check: nil,
	})
	path := func(name string) string {
		return "/api/dustpan/v1/namespaces/" + refusalNamespace + "/units/" + ids[name] + "/triggers"
	}
	follows := `{"kind":"follows","source":{"id":"` + ids["net"] + `"}}`
	const review = `{"kind":"review-request-push"}`
	limits := func(body string) {
		t.Helper()
		current, _ := settingsRead(ctx, t, env, settingsRoute)
		resp, _ := settingsPatch(
			ctx,
			t,
			env,
			settingsReq{path: settingsRoute, ifMatch: current.Header.Get("ETag"), body: body},
		)
		if resp.Status != http.StatusOK {
			t.Fatalf("set trigger limits: %d %s", resp.Status, resp.Body)
		}
	}
	// Verify the installation default before changing either setting.
	for i := range 20 {
		step("save trigger "+strconv.Itoa(i+1), http.MethodPost, path("net"), review, http.StatusCreated, nil)
	}
	step("21st trigger", http.MethodPost, path("net"), review, http.StatusUnprocessableEntity,
		inDoc(`"errorCode":"trigger.invalid"`, "trigger limit for this unit is 20"))
	limits(`{"triggers.maxPerUnit":1,"triggers.maxFollowersPerSource":1}`)
	var first triggerDoc
	step("first follower", http.MethodPost, path("app"), follows, http.StatusCreated, decodeTrigger(&first))
	step("replace at both limits", http.MethodPut, path("app")+"/"+first.ID, follows, http.StatusOK, nil)
	step(
		"unit full",
		http.MethodPost,
		path("app"),
		review,
		http.StatusUnprocessableEntity,
		inDoc(`"errorCode":"trigger.invalid"`, "trigger limit for this unit is 1"),
	)
	step(
		"source full",
		http.MethodPost,
		path("db"),
		follows,
		422,
		inDoc(`"errorCode":"trigger.invalid"`, "follower limit for this source is 1"),
	)
	limits(`{"triggers.maxPerUnit":2,"triggers.maxFollowersPerSource":2}`)
	step("unit limit raised", http.MethodPost, path("app"), review, http.StatusCreated, nil)
	var second triggerDoc
	step("source limit raised", http.MethodPost, path("db"), follows, http.StatusCreated, decodeTrigger(&second))
	step(
		"move db to app",
		http.MethodPut,
		path("db")+"/"+second.ID,
		`{"kind":"follows","source":{"id":"`+ids["app"]+`"}}`,
		http.StatusOK,
		nil,
	)
	step(
		"refuse app to db loop",
		http.MethodPut,
		path("app")+"/"+first.ID,
		`{"kind":"follows","source":{"id":"`+ids["db"]+`"}}`,
		http.StatusConflict,
		inDoc(`"errorCode":"trigger.cycle"`, "app", "db"),
	)
	limits(`{"triggers.maxPerUnit":1,"triggers.maxFollowersPerSource":1}`)
	step("replace above lowered limits", http.MethodPut, path("app")+"/"+first.ID, follows, http.StatusOK, nil)
	step(
		"existing triggers remain",
		http.MethodGet,
		path("app"),
		"",
		http.StatusOK,
		inDoc(first.ID, "review-request-push"),
	)
}
