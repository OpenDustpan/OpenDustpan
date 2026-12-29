//go:build e2e

package e2e_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// jobRefProtectedAgent is the User-Agent of the requests of this scenario. The
// route coverage check counts requests that do not carry the harness agent.
const jobRefProtectedAgent = "opendustpan-e2e-job-ref-protected"

var errRefProtected = errors.New("the job document has not the expected refProtected value")

// TestJobRefProtected starts jobs whose location has no connection, one with the name
// of a protected branch and one with another name. It reads the refProtected flag of
// each job answer on a server of each store: no Git host says what the ref names, so
// the flag is false. TestJobSourceOpenTofu has the start from a protected branch.
func TestJobRefProtected(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatalf("stores: %v", err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()
			skipWithoutStore(t, store)

			// The runner management API needs the public URL, which the sign-in setup gives.
			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)

			jobRefProtectedScenario(t, env)
		})
	}
}

// refProtectedStartBody returns the body of a start from the ref.
func refProtectedStartBody(ref string) string {
	return fmt.Sprintf(`{"unit":{"tool":"opentofu","name":%q},"operation":"plan","pool":%q,`+
		`"location":{"repository":"acme/infra","ref":%q,"directory":"net"},"reason":"e2e"}`,
		jobsUnit, jobsPool, ref)
}

// refProtectedOf reads the refProtected flag of a job answer. An answer
// without the field is an error: the answer shows the false value too.
func refProtectedOf(body string) (bool, error) {
	var doc struct {
		RefProtected *bool `json:"refProtected"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return false, fmt.Errorf("decode job: %w", err)
	}

	if doc.RefProtected == nil {
		return false, fmt.Errorf("%w: no refProtected in %s", errRefProtected, body)
	}

	return *doc.RefProtected, nil
}

// refProtectedSet checks that the job answer has refProtected true.
func refProtectedSet(body string) error {
	got, err := refProtectedOf(body)
	if err != nil {
		return err
	}

	if !got {
		return fmt.Errorf("%w: got false, want true in %s", errRefProtected, body)
	}

	return nil
}

// refProtectedUnset checks that the job answer has refProtected false.
func refProtectedUnset(body string) error {
	got, err := refProtectedOf(body)
	if err != nil {
		return err
	}

	if got {
		return fmt.Errorf("%w: got true, want false in %s", errRefProtected, body)
	}

	return nil
}

func jobRefProtectedScenario(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()

	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobRefProtectedAgent, Name: "create the workspace", Method: http.MethodPost,
		Path: "/api/v2/organizations/" + e2e.Namespace + "/workspaces",
		Body: `{"data":{"type":"workspaces","attributes":{"name":"` + jobsUnit + `"}}}`,
		Want: http.StatusCreated, Scheme: "", Check: nil,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobRefProtectedAgent, Name: "create the runner pool", Method: http.MethodPost,
		Path: "/api/dustpan/v1/namespaces/" + e2e.Namespace + "/runner-pools",
		Body: `{"name":"` + jobsPool + `","purpose":"jobs"}`,
		Want: http.StatusCreated, Scheme: "token", Check: nil,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobRefProtectedAgent, Name: "protect the branch main", Method: http.MethodPut,
		Path: sourceFilterPath,
		Body: `{"submodules":[],"largeFiles":[],"failOnDenied":false,"protectedBranches":["main"]}`,
		Want: http.StatusOK, Scheme: "token", Check: nil,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobRefProtectedAgent, Name: "name a protected branch with no connection", Method: http.MethodPost,
		Path: jobsRoute, Body: refProtectedStartBody("main"), Want: http.StatusCreated, Scheme: "token",
		Check: refProtectedUnset,
	})
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: jobRefProtectedAgent, Name: "start a job from another branch", Method: http.MethodPost,
		Path: jobsRoute, Body: refProtectedStartBody("feature/x"), Want: http.StatusCreated, Scheme: "token",
		Check: refProtectedUnset,
	})
}
