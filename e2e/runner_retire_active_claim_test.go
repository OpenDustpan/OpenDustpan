//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// TestRunnerRetireDuringPlan checks a retire during a claimed plan. Retirement expires
// the claim in the same transaction, so the next poll can take it over.
func TestRunnerRetireDuringPlan(t *testing.T) {
	t.Parallel()

	stores, err := e2e.Databases()
	if err != nil {
		t.Fatal(err)
	}

	for _, store := range stores {
		t.Run(string(store), func(t *testing.T) {
			t.Parallel()

			env := e2e.NewEnvWithSignIn(t.Context(), t, e2e.NoCLI(), store)
			retireDuringPlan(t, env)
		})
	}
}

func retireDuringPlan(t *testing.T, env *e2e.Env) {
	t.Helper()

	ctx := t.Context()
	poolID := makeLoopPool(t, env)
	first := env.JoinFakeRunner(ctx, t, e2e.Namespace, poolID, "first")
	next := env.JoinFakeRunner(ctx, t, e2e.Namespace, poolID, "next")
	jobID := startLoopJob(t, env)
	work := first.Poll(ctx, t, 0)
	if work == nil || work.Job != jobID || work.Operation == "" {
		t.Fatal("first poll did not claim the submitted plan")
	}
	checkPlanOwner(t, env, jobID, first.ID(), 1)

	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: loopAgent, Name: "retire the runner holding the plan", Method: http.MethodPost,
		Path: base + "/runners/" + first.ID() + "/retire",
		Body: "", Want: http.StatusNoContent, Scheme: "token", Check: nil,
	})
	checkLoopMembers(t, env, base+"/runner-pools/"+poolID, loopMember{ID: next.ID(), Draining: false})

	checkRetiredPoll(t, first)

	again := next.Poll(ctx, t, 0)
	if again == nil || again.Job != jobID || again.Phase != work.Phase ||
		again.Operation != work.Operation || again.Token != work.Token+1 {
		t.Fatal("expected immediate takeover of the same plan with the next claim token")
	}

	// Both stores set expiry to database time plus the lease.
	// Use the replacement claim's own lease even on a binary server.
	if again.ExpiresAt.IsZero() || again.Lease <= 0 {
		t.Fatal("the replacement claim has no valid expiry and lease")
	}
	takenAt := again.ExpiresAt.Add(-again.Lease.Std())
	if !takenAt.Before(work.ExpiresAt) {
		t.Fatal("the first lease could have expired naturally before takeover")
	}
	checkPlanOwner(t, env, jobID, next.ID(), 2)
	checkRetirementAudit(t, env, poolID, first.ID())
}

func checkPlanOwner(t *testing.T, env *e2e.Env, jobID, runnerID string, claims int) {
	t.Helper()

	doc := realRunRead(t, env, jobID)
	if doc.State != "running" || len(doc.Phases) != 1 || doc.Phases[0].Kind != "plan" ||
		doc.Phases[0].Executor != runnerID || doc.Phases[0].Claims != claims {
		t.Fatalf("want one running plan owned by %s with %d claims", runnerID, claims)
	}
}

func checkRetiredPoll(t *testing.T, first *e2e.FakeRunner) {
	t.Helper()

	resp := first.PollResponse(t.Context(), t)
	var refusal protocol.Error
	if resp.Status != http.StatusForbidden || json.Unmarshal(resp.Body, &refusal) != nil ||
		refusal.Code != protocol.ErrorRetired {
		t.Fatalf("retired runner poll = %d, want 403 retired", resp.Status)
	}
}

func checkRetirementAudit(t *testing.T, env *e2e.Env, poolID, runnerID string) {
	t.Helper()

	entries, err := fetchAuditEntries(t.Context(), env, e2e.Namespace)
	if err != nil {
		t.Fatal(err)
	}

	var count int
	for i := range entries {
		entry := &entries[i]
		if !slices.Contains(entry.Changes, e2eAuditChange{Key: "event", Old: nil, New: "runner-retired"}) {
			continue
		}

		count++
		if entry.ObjectID != poolID || entry.Outcome != "success" ||
			!slices.Contains(entry.Changes, e2eAuditChange{Key: "runner", Old: nil, New: runnerID}) {
			t.Fatal("retirement audit entry does not record success for the expected pool and runner")
		}
	}

	if count != 1 {
		t.Fatalf("got %d retirement audit entries, want one", count)
	}
}
