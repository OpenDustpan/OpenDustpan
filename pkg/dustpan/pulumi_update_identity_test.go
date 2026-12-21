package dustpan_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/stack"
)

func TestPulumiUpdateIdentity(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.bindJobToStack(t)
	e.setApplyPhase(t, "job-1")

	jobUpdate := completePulumiUpdate(t, e.f, e.token)
	if jobUpdate.JobID != "job-1" || string(jobUpdate.ID) == jobUpdate.JobID {
		t.Fatalf("job update %q has job ID %q, want a distinct job ID job-1", jobUpdate.ID, jobUpdate.JobID)
	}

	cli := completePulumiUpdate(t, e.f, adminToken)
	if cli.JobID != "" || cli.ID == jobUpdate.ID || string(cli.ID) == jobUpdate.JobID {
		t.Fatalf("CLI update %q has job ID %q, want a separate update and no job ID", cli.ID, cli.JobID)
	}
}

func completePulumiUpdate(t *testing.T, f fixture, credential string) stack.Update {
	t.Helper()

	const path = "/api/stacks/acme/web/prod/update"

	var created struct {
		ID stack.UpdateID `json:"updateID"`
	}

	status, body := f.do(t, http.MethodPost, path, credential, "{}")
	if status != http.StatusOK || json.Unmarshal([]byte(body), &created) != nil || created.ID == "" {
		t.Fatalf("create update returned %d, want 200 and an update ID", status)
	}

	target := path + "/" + string(created.ID)

	var started gateUpdateStarted

	status, body = f.do(t, http.MethodPost, target, credential, "{}")
	if status != http.StatusOK || json.Unmarshal([]byte(body), &started) != nil || started.Token == "" {
		t.Fatalf("start update returned %d, want 200 and a lease", status)
	}

	status, _ = doWithAuth(t, f, authRequest{
		method: http.MethodPost, path: target + "/complete",
		auth: "update-token " + started.Token, body: `{"status":"succeeded"}`,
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
