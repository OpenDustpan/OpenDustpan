package dustpan_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// startUpdateAs creates and starts an update of acme/web/prod with token, and
// returns its path.
func (e gateEnv) startUpdateAs(t *testing.T, token string) string {
	t.Helper()

	path := e.createdUpdate(t, token, "update")
	status, body := e.send(t, token, stackReq(http.MethodPost, path, "{}"))
	if status != http.StatusOK {
		t.Fatalf("start update = %d %s, want 200", status, body)
	}

	return path
}

// checkOtherUpdateAnswer fails the test unless the answer is the 403 of a job that
// cancels an update that it did not start, with the next step for a person.
func checkOtherUpdateAnswer(t *testing.T, status int, body string) {
	t.Helper()

	if status != http.StatusForbidden || !strings.Contains(body, identity.JobTokenWriteText) {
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

	status, body := e.send(t, e.token, stackReq(http.MethodPost, own+"/cancel", ""))
	if status != http.StatusOK {
		t.Fatalf("cancel of the own update = %d %s, want 200", status, body)
	}

	// The start of this update fails when the own update still holds the stack.
	other := e.startUpdateAs(t, adminToken)
	cancel := stackReq(http.MethodPost, other+"/cancel", "")

	status, body = e.send(t, e.token, cancel)
	checkOtherUpdateAnswer(t, status, body)

	if n := e.otherUpdateEntries(t); n != 1 {
		t.Fatalf("denied entries of the cancel = %d, want 1", n)
	}

	if status, body = e.send(t, adminToken, stackReq(http.MethodGet, other, "")); status != http.StatusOK ||
		!strings.Contains(body, "running") {
		t.Fatalf("update after the refusal = %d %s, want a running update", status, body)
	}

	if status, body = e.send(t, adminToken, cancel); status != http.StatusOK {
		t.Fatalf("cancel by a person = %d %s, want 200", status, body)
	}
}

// TestCancelingJobCannotCancelUpdate checks that ownership does not grant
// another action during the grace period of a canceled job.
func TestCancelingJobCannotCancelUpdate(t *testing.T) {
	t.Parallel()
	e := setupJobTokenStateGate(t)
	e.bindJobToStack(t)
	e.setApplyPhase(t, "job-1")
	own := e.startUpdateAs(t, e.token)
	e.cancelJob(t, 0)
	before := e.denied(t)
	status, body := e.send(t, e.token, stackReq(http.MethodPost, own+"/cancel", ""))
	if status != http.StatusForbidden || !strings.Contains(body, identity.JobTokenCancelingText) ||
		e.denied(t) != before+1 {
		t.Fatalf("cancel during grace = %d %s, want 403 and one denial", status, body)
	}
	status, body = e.send(t, adminToken, stackReq(http.MethodGet, own, ""))
	if status != http.StatusOK || !strings.Contains(body, "running") {
		t.Fatalf("after refusal = %d %s, want running", status, body)
	}

	status, body = e.send(t, adminToken, stackReq(http.MethodPost, own+"/cancel", ""))
	if status != http.StatusOK {
		t.Fatalf("cancel by a person = %d %s, want 200", status, body)
	}
}

// TestJobImportMeetsTheRunningUpdateOfAPerson imports state with a job token while
// the update of a person runs. The answer is the conflict, and the log has no
// denied entry of a cancel, because the job canceled nothing.
func TestJobImportMeetsTheRunningUpdateOfAPerson(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.bindJobToStack(t)
	e.setApplyPhase(t, "job-1")
	e.startUpdateAs(t, adminToken)

	status, body := e.send(t, e.token, stackReq(http.MethodPost, "/import", gateDeployment))
	if status != http.StatusConflict {
		t.Fatalf("import = %d %s, want 409", status, body)
	}

	if n := e.otherUpdateEntries(t); n != 0 {
		t.Fatalf("denied entries of a cancel = %d, want 0", n)
	}
}

// otherUpdateEntries counts the denied entries of acme for the cancel of an update
// that job-1 did not start.
func (e gateEnv) otherUpdateEntries(t *testing.T) int {
	t.Helper()

	list, err := e.f.store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	found := 0

	for i := range list.Entries {
		entry := list.Entries[i]
		if entry.Outcome == audit.OutcomeDenied && entry.Action == string(identity.ActionUnitWrite) &&
			entry.JobID == "job-1" && strings.Contains(entry.Reason, "the job may not write the stack") {
			found++
		}
	}

	return found
}
