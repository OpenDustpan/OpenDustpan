//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// jobProxySandboxDocsPage is the guide that this step runs.
const jobProxySandboxDocsPage = "docs/guides/job-proxy-sandbox.md"

// TestJobProxySandboxDocs proves that the commands of the sandbox guide run
// as written against the real server on each store: it makes the pool of the
// page with its isolation kinds, saves and reads the proxy settings of the
// pool, and reads the rendered rules of the unit of the page.
func TestJobProxySandboxDocs(t *testing.T) {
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

			jobProxySandboxDocsScenario(t.Context(), t, env)
		})
	}
}

// jobProxySandboxDocsScenario runs the page's commands against env.
func jobProxySandboxDocsScenario(ctx context.Context, t *testing.T, env *e2e.Env) {
	t.Helper()

	jobProxySandboxDocsPageText(t)

	checkReady(ctx, t, env)

	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create the workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + jobsUnit + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: nil,
	})

	// The page's create of the pool with its isolation kinds.
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "create the pool of the page", Method: http.MethodPost,
		Path: base + "/runner-pools",
		Body: `{"name":"` + jobsPool + `","purpose":"jobs","isolation":["firecracker","gvisor"]}`,
		Want: http.StatusCreated, Scheme: "token",
		Check: func(body string) error {
			var pool struct {
				Isolation []string `json:"isolation"`
			}

			if err := json.Unmarshal([]byte(body), &pool); err != nil {
				return fmt.Errorf("%w: the pool answer is not a pool: %s: %w", errRouteScenario, body, err)
			}

			if len(pool.Isolation) != 2 {
				return fmt.Errorf("%w: the pool answer %s holds no isolation kinds", errRouteScenario, body)
			}

			return nil
		},
	})

	// The page's save of the proxy settings of the pool.
	env.APIStepWithHeaders(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "save the proxy settings of the pool", Method: http.MethodPut,
		Path: base + "/runner-pools/" + jobsPool + "/proxy-settings",
		Body: `{"allowedRanges":["10.20.0.0/16"],"upstreamProxy":"http://proxy.example.com:3128",` +
			`"upstreamCredential":{"username":"runner","password":"sb-docs-password"}}`,
		Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			if !strings.Contains(body, `"credentialSet":true`) {
				return fmt.Errorf("%w: the save of the proxy settings answers %s", errRouteScenario, body)
			}

			return nil
		},
	}, map[string]string{"Content-Type": "application/json"})

	// The page's read of the settings: the credential is write-only.
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobsAgent, Name: "read the proxy settings of the pool", Method: http.MethodGet,
		Path: base + "/runner-pools/" + jobsPool + "/proxy-settings",
		Body: "", Want: http.StatusOK, Scheme: "token",
		Check: func(body string) error {
			if !strings.Contains(body, "proxy.example.com:3128") || !strings.Contains(body, `"credentialSet":true`) {
				return fmt.Errorf("%w: the read of the proxy settings answers %s", errRouteScenario, body)
			}

			if strings.Contains(body, "sb-docs-password") {
				return fmt.Errorf("%w: the read of the proxy settings shows the password: %s", errRouteScenario, body)
			}

			return nil
		},
	})

	// The page's read of the rendered rules, with the unit ID of the page.
	call := jobProxySandboxCaller(ctx, t, env)
	unit := base + "/units/" + jobProxySandboxUnitID(t, call, base) + "/proxy-rules/rendered"

	body := call(http.MethodGet, unit+"?operation=plan", "")
	if !strings.Contains(body, `"operation":"plan"`) {
		t.Fatalf("the rendered rules of the unit = %s, want the plan view", body)
	}
}

// errRouteScenario marks the failure of a step of the scenario.
var errRouteScenario = errors.New("the scenario of the sandbox guide failed")

// jobProxySandboxCaller sends one command of the page and wants the answer
// 200.
func jobProxySandboxCaller(ctx context.Context, t *testing.T, env *e2e.Env) func(method, path, body string) string {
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

// jobProxySandboxUnitID returns the unit ID of the workspace that the step
// made.
func jobProxySandboxUnitID(t *testing.T, call func(method, path, body string) string, base string) string {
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

// jobProxySandboxDocsPageText fails unless the page holds the isolation
// kinds of the pool, the reason and the exit code of the probe, and the paths
// of its commands.
func jobProxySandboxDocsPageText(t *testing.T) {
	t.Helper()

	root, err := os.OpenRoot("..")
	if err != nil {
		t.Fatalf("open the repository: %v", err)
	}

	data, readErr := root.ReadFile(jobProxySandboxDocsPage)
	if closeErr := root.Close(); readErr != nil || closeErr != nil {
		t.Fatalf("read %s: %v %v", jobProxySandboxDocsPage, readErr, closeErr)
	}

	page := string(data)

	for _, want := range []string{
		"network-not-isolated",
		"exit code 72",
		"`dustpan-launcher forward`",
		"127.0.0.1:3128",
		"the proxy socket does not answer, so no step runs",
		"the forwarder cannot listen, so no step runs",
		"firecracker",
		"gvisor",
		"runner-pools/builders/proxy-settings",
		`proxy-rules/rendered?operation=plan`,
		`"isolation":["firecracker","gvisor"]`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("%s does not hold %q", jobProxySandboxDocsPage, want)
		}
	}
}
