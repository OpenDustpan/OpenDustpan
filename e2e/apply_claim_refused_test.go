//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// TestClaimRefusesAStoredApply proves that a runner gets no phase of an apply job or
// of a destroy job that the start did not check, on a server of each store. The test writes the
// job in the database, as a restore or a server of another version could. The
// claim fails the job, because the server cannot give the code of the job to the
// runner and cannot check the claim on the resources.
func TestClaimRefusesAStoredApply(t *testing.T) {
	t.Parallel()

	for _, store := range databasesUnderTest(t) {
		for name, change := range map[string]func(*e2e.Env, string){
			"apply":   func(env *e2e.Env, id string) { env.AddApplyPhase(t.Context(), t, id) },
			"destroy": func(env *e2e.Env, id string) { env.AddDestroyPhase(t.Context(), t, id) },
		} {
			t.Run(string(store)+"/"+name, func(t *testing.T) {
				t.Parallel()

				claimRefusesAStoredChange(t, store, change)
			})
		}
	}
}

// claimRefusesAStoredChange is TestClaimRefusesAStoredApply on one store, for a stored
// plan job that change makes a job that changes resources.
func claimRefusesAStoredChange(t *testing.T, store e2e.Store, change func(env *e2e.Env, id string)) {
	t.Helper()

	ctx := t.Context()
	env := e2e.NewEnvWithRealTimeSignIn(ctx, t, e2e.NoCLI(), store)

	plan := startAPlanInAPool(t, env)
	change(env, plan.job)

	fake := env.JoinFakeRunner(ctx, t, e2e.Namespace, plan.pool, "builder-1")
	if work := fake.Poll(ctx, t, pollWait); work != nil {
		t.Fatalf("poll = %+v, want no work", work)
	}

	var doc struct {
		State  string `json:"state"`
		Reason string `json:"reason"`
	}

	status, body, err := env.APIStatus(ctx, http.MethodGet, jobPath(e2e.Namespace, plan.job), "")
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(body), &doc) != nil {
		t.Fatalf("read the job = %d, %v: %s", status, err, body)
	}

	for _, part := range []string{"the code of the job", "the claim on the resources"} {
		if doc.State != "failed" || !strings.Contains(doc.Reason, part) {
			t.Fatalf("job = %+v, want failed with a reason that names %q", doc, part)
		}
	}
}
