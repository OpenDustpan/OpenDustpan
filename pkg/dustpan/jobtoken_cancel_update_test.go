package dustpan_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// startUpdateAs creates and starts an update of acme/web/prod with token, and
// returns its ID.
func (e gateEnv) startUpdateAs(t *testing.T, token string) string {
	t.Helper()

	var created struct {
		UpdateID string `json:"updateID"`
	}

	status, body := e.send(t, token, stackReq(http.MethodPost, "/update", "{}"))
	if status != http.StatusOK || json.Unmarshal([]byte(body), &created) != nil || created.UpdateID == "" {
		t.Fatalf("create update = %d %s, want 200", status, body)
	}

	status, body = e.send(t, token, stackReq(http.MethodPost, "/update/"+created.UpdateID, "{}"))
	if status != http.StatusOK {
		t.Fatalf("start update = %d %s, want 200", status, body)
	}

	return created.UpdateID
}

// checkOtherUpdateAnswer fails the test unless the answer is the 403 of a job that
// cancels an update that it did not start, with the next step for a person.
func checkOtherUpdateAnswer(t *testing.T, status int, body string) {
	t.Helper()

	if status != http.StatusForbidden || !strings.Contains(body, "only an update that its own job started") ||
		!strings.Contains(body, "outside the job") {
		t.Fatalf("status %d, body %s, want the 403 of a cancel of another update", status, body)
	}
}

// TestJobTokenCancelsOnlyTheUpdateOfItsJob cancels a running update with the job
// token of a job in its apply phase. The job cancels its own update. It does not
// cancel the update of a person: the update stays, and one denied audit entry
// names the job. The person then cancels it.
func TestJobTokenCancelsOnlyTheUpdateOfItsJob(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.bindJobToStack(t)
	e.setApplyPhase(t, "job-1")

	own := e.startUpdateAs(t, e.token)

	status, body := e.send(t, e.token, stackReq(http.MethodPost, "/update/"+own+"/cancel", ""))
	if status != http.StatusOK {
		t.Fatalf("cancel of the own update = %d %s, want 200", status, body)
	}

	// The start of this update fails when the own update still holds the stack.
	other := e.startUpdateAs(t, adminToken)
	cancel := stackReq(http.MethodPost, "/update/"+other+"/cancel", "")

	status, body = e.send(t, e.token, cancel)
	checkOtherUpdateAnswer(t, status, body)
	checkOtherUpdateEntry(t, e)

	if status, body = e.send(t, adminToken, stackReq(http.MethodGet, "/update/"+other, "")); status != http.StatusOK ||
		!strings.Contains(body, "running") {
		t.Fatalf("update after the refusal = %d %s, want a running update", status, body)
	}

	if status, body = e.send(t, adminToken, cancel); status != http.StatusOK {
		t.Fatalf("cancel by a person = %d %s, want 200", status, body)
	}
}

// checkOtherUpdateEntry fails the test unless acme has one denied entry for the
// cancel of another update, with the ID of the job.
func checkOtherUpdateEntry(t *testing.T, e gateEnv) {
	t.Helper()

	list, err := e.f.store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	found := 0

	for i := range list.Entries {
		entry := list.Entries[i]
		if entry.Outcome == audit.OutcomeDenied && entry.Action == string(identity.ActionUnitWrite) &&
			entry.JobID == "job-1" && strings.Contains(entry.Reason, "did not start the update") {
			found++
		}
	}

	if found != 1 {
		t.Fatalf("denied entries of the cancel = %d, want 1: %+v", found, list.Entries)
	}
}
