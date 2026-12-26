//go:build e2e

package e2e_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"testing"

	"opendustpan.org/opendustpan/e2e"
	"opendustpan.org/opendustpan/pkg/runner"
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

	jobSession := env.OpenSession(ctx, t, first.Handoff(ctx, t, work.Operation))
	if status, _ := first.ClaimHeartbeat(t, work.Operation); status != http.StatusOK {
		t.Fatalf("live heartbeat = %d", status)
	}
	if status, _ := jobSession.Post(ctx, t, protocol.PathSessionRenew, nil); status != http.StatusOK {
		t.Fatalf("live session renewal = %d", status)
	}
	before := runnerAuditCounts(t, env)
	base := "/api/dustpan/v1/namespaces/" + e2e.Namespace
	env.APIStepA(ctx, t, e2e.APIStepSpec{
		UserAgent: loopAgent, Name: "retire the runner holding the plan", Method: http.MethodPost,
		Path: base + "/runners/" + first.ID() + "/retire",
		Body: "", Want: http.StatusNoContent, Scheme: "token", Check: nil,
	})
	env.CheckStoredRetirement(t, first.ID(), poolID, jobSession.ID, work)
	checkRetirementAudit(t, env, poolID, first.ID(), before.namespace)
	if len(runnerAuditEntries(t, env, "@server")) != before.server {
		t.Fatal("retirement wrote a server audit entry")
	}
	checkLoopMembers(t, env, base+"/runner-pools/"+poolID, loopMember{ID: next.ID(), Draining: false})

	again := checkPlanTakeover(t, next, work)
	after := runnerAuditCounts(t, env)
	if after.server != before.server {
		t.Fatal("unexpected server entry before the retired requests")
	}
	// The heartbeat and poll share a refusal key. Send the heartbeat
	// first so its own denial must name the runner and the route.
	status, body := first.ClaimHeartbeat(t, work.Operation)
	checkRetiredResponse(t, status, body)
	checkRetiredPoll(t, first)
	status, body = jobSession.Post(ctx, t, protocol.PathSessionRenew, nil)
	checkRetiredResponse(t, status, body)
	checkRetiredDenials(t, env, first.ID(), after)
	checkPlanOwner(t, env, jobID, next.ID(), 2)
	checkReplacementClaim(t, env, next.ID(), again)
}

func checkReplacementClaim(t *testing.T, env *e2e.Env, id string, again *protocol.Work) {
	t.Helper()
	if !e2e.UseBinaryServer() {
		op := env.JobOperation(t.Context(), t, again.Operation)
		if op.Claim.Owner != id || op.Claim.Token != again.Token || !op.Claim.ExpiresAt.Equal(again.ExpiresAt) ||
			op.Attempt != 2 {
			t.Fatal("refusal changed the replacement claim")
		}
	}
}

func checkPlanTakeover(t *testing.T, next *e2e.FakeRunner, work *protocol.Work) *protocol.Work {
	t.Helper()
	again := next.Poll(t.Context(), t, 0)
	if again == nil || again.Job != work.Job || again.Phase != work.Phase ||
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
	return again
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
	checkRetiredResponse(t, resp.Status, resp.Body)
}

func checkRetiredResponse(t *testing.T, status int, body []byte) {
	t.Helper()
	var got map[string]string
	if status != http.StatusForbidden || json.Unmarshal(body, &got) != nil ||
		!maps.Equal(got, map[string]string{"code": protocol.ErrorRetired, "message": runner.ErrRetired.Error()}) {
		t.Fatalf("retired request = %d, want only 403 retired", status)
	}
}

func checkRetiredDenials(t *testing.T, env *e2e.Env, id string, before runnerAuditSize) {
	t.Helper()
	entries := runnerAuditEntries(t, env, "@server")
	nsCount := len(runnerAuditEntries(t, env, e2e.Namespace))
	if len(entries) != before.server+2 || nsCount != before.namespace {
		t.Fatalf(
			"unexpected refusal audit count: server delta %d, namespace delta %d",
			len(entries)-before.server,
			nsCount-before.namespace,
		)
	}
	beat, sess := &entries[1], &entries[0]
	if beat.Subject != id || beat.Action != "runner.request.refused" || beat.Outcome != "denied" ||
		beat.Reason != "runner-retired on POST "+protocol.PathHeartbeat {
		t.Fatal("wrong retired heartbeat audit")
	}
	if sess.Subject != "unverified-launcher" || sess.Action != "runner.session.refused" ||
		sess.Outcome != "denied" || sess.Reason != "session check refused: reason session-retired on POST "+protocol.PathSessionRenew {
		t.Fatal("wrong retired session audit")
	}
}

func checkRetirementAudit(t *testing.T, env *e2e.Env, poolID, runnerID string, before int) {
	t.Helper()
	entries := runnerAuditEntries(t, env, e2e.Namespace)
	if len(entries) != before+1 {
		t.Fatalf("retire added %d entries, want one", len(entries)-before)
	}
	entry := &entries[0]
	if entry.Subject != e2e.Subject || entry.Action != "namespace:manage-runners" || entry.Kind != "change" ||
		entry.Object != e2e.Namespace || entry.Outcome != "success" || entry.ObjectID != poolID ||
		!slices.Equal(
			entry.Changes,
			[]e2eAuditChange{{Key: "event", Old: nil, New: "runner-retired"}, {Key: "runner", Old: nil, New: runnerID}},
		) {
		t.Fatal("wrong retirement actor, action, pool or runner")
	}
}
