//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// jobProxyRuntimeDocsPage is the guide that this step runs.
const jobProxyRuntimeDocsPage = "docs/guides/job-proxy-runtime.md"

// TestE2EJobProxyRuntimeDocsPage proves that the commands of the job proxy
// runtime guide run as written against the real server on each store. It reads
// the joined set of a unit with no proxy rules, saves the proxy settings of a
// pool, reads them back, and reads the rendered rules that the blocked line
// points to.
func TestE2EJobProxyRuntimeDocsPage(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			if store == e2e.StorePostgres && e2e.PostgresURL() == "" {
				t.Skip("set DUSTPAN_TEST_POSTGRES_URL to run the PostgreSQL suite")
			}

			env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)

			jobProxyRuntimeDocsScenario(t.Context(), t, env)
		})
	}
}

// jobProxyRuntimeDocsScenario runs the page's commands against env.
func jobProxyRuntimeDocsScenario(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	jobProxyRuntimeDocsPageText(t)

	checkReady(ctx, t, env)

	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create the workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + jobsUnit + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: nil,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create the runner pool", Method: http.MethodPost,
		Path: base + "/runner-pools", Body: `{"name":"` + jobsPool + `","purpose":"jobs"}`,
		Want: http.StatusCreated, Scheme: "token", Check: nil,
	})

	call := jobProxyRuntimeCaller(ctx, t, env)

	unit := base + "/units/" + jobProxyRuntimeUnitID(t, call, base) + "/proxy-rules"
	pool := base + "/runner-pools/" + jobsPool + "/proxy-settings"

	// A unit with no proxy rules has an empty joined set: no proxy starts.
	body := call(http.MethodGet, unit, "")
	if !strings.Contains(body, `"joined"`) || strings.Contains(body, `"id"`) {
		t.Fatalf("the proxy rules of a unit with no rules = %s, want an empty joined set", body)
	}

	// The page's save of the private range, the upstream proxy and the credential.
	body = call(http.MethodPut, pool,
		`{"allowedRanges":["10.20.0.0/16"],"upstreamProxy":"http://proxy.example.com:3128",`+
			`"upstreamCredential":{"username":"runner","password":"`+proxyPassword+`"}}`)
	wantBodyHas(t, "save the pool proxy settings", body, `"10.20.0.0/16"`, `"credentialSet":true`)

	// The page's read: the credential is write-only.
	body = call(http.MethodGet, pool, "")
	wantBodyHas(t, "read the pool proxy settings", body,
		`"upstreamProxy":"http://proxy.example.com:3128"`, `"credentialSet":true`, `"source":"set"`)

	if strings.Contains(body, proxyPassword) {
		t.Fatalf("the read of the pool proxy settings shows the password: %s", body)
	}

	// The command that the blocked line points to.
	body = call(http.MethodGet, unit+"/rendered?operation=plan", "")
	wantBodyHas(t, "render the plan view", body, `"operation":"plan"`)
}

// jobProxyRuntimeCall sends one command of the page and wants the answer 200.
func jobProxyRuntimeCaller(ctx context.Context, t *testing.T, env *e2e.Env) func(method, path, body string) string {
	t.Helper()

	return func(method, path, body string) string {
		t.Helper()

		status, answer, err := env.ServerAPIStatus(ctx, method, path, body)
		if err != nil || status != http.StatusOK {
			t.Fatalf("%s %s answers %d, %v: %s", method, path, status, err, answer)
		}

		return answer
	}
}

// jobProxyRuntimeUnitID returns the unit ID of the workspace that the step made.
func jobProxyRuntimeUnitID(t *testing.T, call func(method, path, body string) string, base string) string {
	t.Helper()

	body := call(http.MethodGet, base+"/units", "")

	var list unitListDoc
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("decode the unit list: %v: %s", err, body)
	}

	for _, u := range list.Units {
		if u.Name == jobsUnit {
			return u.UnitID
		}
	}

	t.Fatalf("the unit list holds no unit %s: %s", jobsUnit, body)

	return ""
}

// jobProxyRuntimeDocsPageText fails unless the page holds the blocked line
// format and the routes that the commands use.
func jobProxyRuntimeDocsPageText(t *testing.T) {
	t.Helper()

	root, err := os.OpenRoot("..")
	if err != nil {
		t.Fatalf("open the repository: %v", err)
	}

	data, readErr := root.ReadFile(jobProxyRuntimeDocsPage)
	if closeErr := root.Close(); readErr != nil || closeErr != nil {
		t.Fatalf("read %s: %v %v", jobProxyRuntimeDocsPage, readErr, closeErr)
	}

	page := string(data)

	for _, want := range []string{
		"blocked by the job proxy: <METHOD> <host><path>: <reason>",
		"runner-pools/builders/proxy-settings",
		"proxy-rules/rendered?operation=plan",
		"allowedRanges",
		"upstreamProxy",
		"credentialSet",
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("%s does not hold %q", jobProxyRuntimeDocsPage, want)
		}
	}
}
