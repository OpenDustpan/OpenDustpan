//go:build e2e

package e2e_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/job"
)

// changeJob makes the stored plan job id a job that changes resources.
type changeJob func(env *e2e.Env, ctx context.Context, tb testing.TB, id string)

// TestClaimRefusesAStoredApply proves that a runner gets no phase of an apply job or
// of a destroy job that the start did not check, on a server of each store. The test writes the
// job in the database, as a restore or a server of another version could. The
// claim fails the job, because the server cannot give the code of the job to the
// runner and cannot check the claim on the resources.
func TestClaimRefusesAStoredApply(t *testing.T) {
	t.Parallel()

	for _, store := range databasesUnderTest(t) {
		for name, change := range map[string]changeJob{
			"apply":   (*e2e.Env).AddApplyPhase,
			"destroy": (*e2e.Env).AddDestroyPhase,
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
func claimRefusesAStoredChange(t *testing.T, store e2e.Store, change changeJob) {
	t.Helper()

	env := e2e.NewEnvWithRealTimeSignIn(t.Context(), t, e2e.NoCLI(), store)

	c, claims := pollAPhaseOf(t, env, func(id string) { change(env, t.Context(), t, id) })
	if claims {
		t.Fatalf("the runner got the job %s, want a refusal of the claim", c.job)
	}

	wantMissingPart(t, env, c.job)
}

// claimAChange is claimAPhaseOf for a job that changes resources. The server refuses the
// claim of such a job while one of its parts is missing. Then claimAChange checks that
// refusal and returns false, and the test ends. Any other refusal fails the test. When
// the server has each part, it returns the claim and the test runs the job.
func claimAChange(t *testing.T, env *e2e.Env, change func(id string)) (claimed, bool) {
	t.Helper()

	c, ok := pollAPhaseOf(t, env, change)
	if !ok {
		wantMissingPart(t, env, c.job)
		t.Log("the server refuses a job that changes resources, because a part is missing: the job does not run")
	}

	return c, ok
}

// wantMissingPart checks that the claim failed the job id because the server cannot give
// its code to the runner, cannot check the claim on the resources, or both, and for no
// other reason.
func wantMissingPart(t *testing.T, env *e2e.Env, id string) {
	t.Helper()

	var doc struct {
		State  string `json:"state"`
		Reason string `json:"reason"`
	}

	status, body, err := env.APIStatus(t.Context(), http.MethodGet, jobPath(e2e.Namespace, id), "")
	if err != nil || status != http.StatusOK || json.Unmarshal([]byte(body), &doc) != nil {
		t.Fatalf("read the job = %d, %v: %s", status, err, body)
	}

	const refused = "the claim is refused: "

	source, claim := job.ErrNoSource.Error(), job.ErrNoResourceClaim.Error()
	reasons := []string{refused + source + "; " + claim, refused + source, refused + claim}

	if doc.State != "failed" || !slices.Contains(reasons, doc.Reason) {
		t.Fatalf("job = %+v, want failed with one of the reasons %q", doc, reasons)
	}
}
