package dustpan_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// planStackPath is the path of the stack that the job of these tests holds.
const planStackPath = "/api/stacks/acme/web/prod"

func stackReq(method, path, body string) gateReq {
	return gateReq{method: method, path: planStackPath + path, body: body, scheme: schemeToken, user: ""}
}

// deniedEntries counts the denied entries of acme for action.
func (e gateEnv) deniedEntries(t *testing.T, action identity.Action) int {
	t.Helper()

	list, err := e.f.store.List(t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}

	denied := 0

	for i := range list.Entries {
		if list.Entries[i].Action == string(action) && list.Entries[i].Outcome == audit.OutcomeDenied {
			denied++
		}
	}

	return denied
}

// planWrite is one request that changes the unit of a job and that a job token
// of a plan phase must not make.
type planWrite struct {
	name   string
	action identity.Action
	req    gateReq
}

func planStackWrites() []planWrite {
	return []planWrite{
		{"update", identity.ActionUnitWrite, stackReq(http.MethodPost, "/update", "{}")},
		{"refresh", identity.ActionUnitWrite, stackReq(http.MethodPost, "/refresh", "{}")},
		{"destroy", identity.ActionUnitWrite, stackReq(http.MethodPost, "/destroy", "{}")},
		{"tags", identity.ActionUnitWrite, stackReq(http.MethodPatch, "/tags", `{"owner":"mallory"}`)},
		{"encrypt", identity.ActionUnitEncrypt, stackReq(http.MethodPost, "/encrypt", `{"plaintext":"YQ=="}`)},
		{
			"batch encrypt", identity.ActionUnitEncrypt,
			stackReq(http.MethodPost, "/batch-encrypt", `{"plaintexts":["YQ=="]}`),
		},
	}
}

// TestJobTokenPlanPhaseChangesNoStack sends each write that a plan phase could
// make on its stack through the real routes. The starter of the job may do
// each of them. Each answer is 403 with one denied entry.
func TestJobTokenPlanPhaseChangesNoStack(t *testing.T) {
	t.Parallel()

	for _, tc := range planStackWrites() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			e.bindJobToStack(t)

			if status, body := e.send(t, e.token, tc.req); status != http.StatusForbidden {
				t.Fatalf("answer = %d %s, want 403", status, body)
			}

			if got := e.deniedEntries(t, tc.action); got != 1 {
				t.Errorf("denied %s entries = %d, want 1", tc.action, got)
			}

			// The same request passes in the apply phase, so the phase is the
			// only reason of the refusal.
			e.setApplyPhase(t, "job-1")

			if status, body := e.send(t, e.token, tc.req); status != http.StatusOK {
				t.Fatalf("answer in the apply phase = %d %s, want 200", status, body)
			}
		})
	}
}

// createdUpdate creates an update of kind with token and returns the path of
// its start.
func (e gateEnv) createdUpdate(t *testing.T, token, kind string) string {
	t.Helper()

	status, body := e.send(t, token, stackReq(http.MethodPost, "/"+kind, "{}"))

	var created struct {
		UpdateID string `json:"updateID"`
	}

	if err := json.Unmarshal([]byte(body), &created); status != http.StatusOK || err != nil {
		t.Fatalf("create %s = %d %s, %v", kind, status, body, err)
	}

	return "/update/" + created.UpdateID
}

// TestJobTokenPlanPhaseStartsOnlyAPreview starts updates that exist. A plan
// phase starts a preview. It does not start an update that a person made, also
// with the path of a preview: the stored kind decides.
func TestJobTokenPlanPhaseStartsOnlyAPreview(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.bindJobToStack(t)

	preview := e.createdUpdate(t, e.token, "preview")
	if status, body := e.send(t, e.token, stackReq(http.MethodPost, preview, "{}")); status != http.StatusOK {
		t.Fatalf("start of a preview = %d %s, want 200", status, body)
	}

	update := e.createdUpdate(t, adminToken, "update")

	status, body := e.send(t, e.token, stackReq(http.MethodPost, update, "{}"))
	checkGateAnswer(t, status, body, http.StatusForbidden)

	if got := e.deniedEntries(t, identity.ActionUnitWrite); got != 1 {
		t.Errorf("denied unit:write entries = %d, want 1", got)
	}

	e.setApplyPhase(t, "job-1")

	if status, body := e.send(t, e.token, stackReq(http.MethodPost, update, "{}")); status != http.StatusOK {
		t.Fatalf("start in the apply phase = %d %s, want 200", status, body)
	}
}

// TestJobTokenPlanPhaseKeepsTheOverrideSwitches proves that a plan phase cannot
// change the switches that allow forced and unlocked writes of its workspace.
func TestJobTokenPlanPhaseKeepsTheOverrideSwitches(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)

	status, body := e.send(t, e.token, gateReq{
		method: http.MethodPut, path: "/api/v2/workspaces/" + e.wsID + "/override-switches",
		body: `{"allow-forced-writes":false,"allow-unlocked-writes":false}`, scheme: schemeBearer, user: "",
	})
	if status != http.StatusForbidden {
		t.Fatalf("answer = %d %s, want 403", status, body)
	}

	if got := e.deniedEntries(t, identity.ActionUnitSetOverrides); got != 1 {
		t.Errorf("denied unit:set-overrides entries = %d, want 1", got)
	}
}

// TestJobTokenPlanPhaseReleasesOnlyItsOwnLock takes the lock of the HTTP backend
// with the token of another job of the same person, and then sends an UNLOCK
// that names this lock with the token of a plan phase. The lock stays. The job
// that holds the lock releases it.
func TestJobTokenPlanPhaseReleasesOnlyItsOwnLock(t *testing.T) {
	t.Parallel()

	const lock = `{"ID":"other-lock"}`

	e := setupJobTokenStateGate(t)
	other := e.addJobToken(t, "job-2")

	if status, body := e.send(t, other, tofuReq("LOCK", "web", lock)); status != http.StatusOK {
		t.Fatalf("lock = %d %s, want 200", status, body)
	}

	if status, body := e.send(t, e.token, tofuReq("UNLOCK", "web", lock)); status != http.StatusForbidden {
		t.Fatalf("unlock of the lock of another job = %d %s, want 403", status, body)
	}

	if status, body := e.send(t, other, tofuReq("UNLOCK", "web", lock)); status != http.StatusOK {
		t.Fatalf("unlock of the own lock = %d %s, want 200: the lock did not stay", status, body)
	}
}
