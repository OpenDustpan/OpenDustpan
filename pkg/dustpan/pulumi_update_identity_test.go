package dustpan_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/stack"
)

// forgedJobBody names another job ID in every spelling that a client could
// try. The job ID of an update comes only from the job token that starts it.
const forgedJobBody = `{"jobID":"job-2","jobId":"job-2","job_id":"job-2"}`

func TestPulumiUpdateIdentity(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.bindJobToStack(t)
	e.setApplyPhase(t, "job-1")

	jobUpdate := completePulumiUpdate(t, e.f, updateCalls{create: e.token, start: e.token, body: forgedJobBody})
	if jobUpdate.JobID != "job-1" || string(jobUpdate.ID) == jobUpdate.JobID {
		t.Fatalf("job update %q has job ID %q, want a distinct job ID job-1", jobUpdate.ID, jobUpdate.JobID)
	}

	seen := map[stack.UpdateID]bool{jobUpdate.ID: true}

	for _, tc := range []struct {
		name  string
		calls updateCalls
	}{
		{"CLI update", updateCalls{create: adminToken, start: adminToken, body: "{}"}},
		{"CLI update with a forged job ID", updateCalls{create: adminToken, start: adminToken, body: forgedJobBody}},
		{"job creates and the CLI starts", updateCalls{create: e.token, start: adminToken, body: "{}"}},
	} {
		cli := completePulumiUpdate(t, e.f, tc.calls)
		if cli.JobID != "" || seen[cli.ID] || string(cli.ID) == jobUpdate.JobID {
			t.Fatalf("%s: update %q has job ID %q, want a new update and no job ID", tc.name, cli.ID, cli.JobID)
		}

		seen[cli.ID] = true
	}
}

// updateCalls names the credential of each call of one update.
type updateCalls struct {
	create, start, body string
}

func completePulumiUpdate(t *testing.T, f fixture, calls updateCalls) stack.Update {
	t.Helper()

	const path = "/api/stacks/acme/web/prod/update"

	var created struct {
		ID stack.UpdateID `json:"updateID"`
	}

	status, body := f.do(t, http.MethodPost, path, calls.create, calls.body)
	if status != http.StatusOK || json.Unmarshal([]byte(body), &created) != nil || created.ID == "" {
		t.Fatalf("create update returned %d, want 200 and an update ID", status)
	}

	target := path + "/" + string(created.ID)

	var started gateUpdateStarted

	status, body = f.do(t, http.MethodPost, target, calls.start, calls.body)
	if status != http.StatusOK || json.Unmarshal([]byte(body), &started) != nil || started.Token == "" {
		t.Fatalf("start update returned %d, want 200 and a lease", status)
	}

	status, _ = doWithAuth(t, f, authRequest{
		method: http.MethodPost, path: target + "/complete",
		auth: "update-token " + started.Token, body: `{"status":"succeeded","jobID":"job-2"}`,
	})
	if status != http.StatusOK {
		t.Fatalf("complete update returned %d, want 200", status)
	}

	ref, err := stack.ParseRef("acme", "web", "prod")
	if err != nil {
		t.Fatalf("stack reference: %v", err)
	}

	got, err := f.store.GetUpdate(t.Context(), ref, created.ID)
	if err != nil {
		t.Fatalf("get update: %v", err)
	}

	if got.ID != created.ID || got.Status != stack.StatusSucceeded {
		t.Fatalf("got update %q with status %q, want %q succeeded", got.ID, got.Status, created.ID)
	}

	return got
}
