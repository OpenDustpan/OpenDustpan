package dustpan_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// personName is the login of the person who holds the locks and made the state in
// these tests.
const personName = "admin"

// nameRequest is one request whose answer names a principal.
type nameRequest struct {
	name string
	// stack is true for a request on the stack of the job, and false for one on
	// its workspace.
	stack bool
	// prep runs before the request.
	prep func(t *testing.T, e gateEnv)
	req  func(e gateEnv) gateReq
}

// personLock takes the lock of acme/web as the person.
func personLock(t *testing.T, e gateEnv) {
	t.Helper()

	if status, body := e.send(t, adminToken, tofuReq("LOCK", "web", `{"ID":"held"}`)); status != http.StatusOK {
		t.Fatalf("lock of the person = %d %s, want 200", status, body)
	}
}

// personManualLock puts a manual lock of the person on unit.
func personManualLock(unit string) func(t *testing.T, e gateEnv) {
	return func(t *testing.T, e gateEnv) {
		t.Helper()

		req := gateReq{
			method: http.MethodPut, path: lockPath + "?unit=" + unit, body: `{"reason":"frozen"}`,
			scheme: schemeBearer, user: "",
		}
		if status, body := e.send(t, adminToken, req); status != http.StatusOK {
			t.Fatalf("manual lock of the person = %d %s, want 200", status, body)
		}
	}
}

// tfeReq is a request to the TFE-compatible API. {ws} in path is the ID of the
// workspace of the job.
func tfeReq(method, path, body string) func(e gateEnv) gateReq {
	return func(e gateEnv) gateReq {
		return gateReq{
			method: method, path: "/api/v2" + strings.ReplaceAll(path, "{ws}", e.wsID), body: body,
			scheme: schemeBearer, user: "",
		}
	}
}

// atNow returns a time after each write as a path segment.
func atNow(e gateEnv) string {
	return strconv.FormatInt(e.now.Add(time.Hour).UnixMilli(), 10)
}

func nameRequests() []nameRequest {
	tofu := func(method, name, body string) func(gateEnv) gateReq {
		return func(gateEnv) gateReq { return tofuReq(method, name, body) }
	}
	list := "/state-versions?filter%5Bworkspace%5D%5Bname%5D=web&filter%5Borganization%5D%5Bname%5D=acme"
	version := func(t *testing.T, e gateEnv) { t.Helper(); e.seedStackVersion(t) }

	return []nameRequest{
		{"workspace", false, personLock, tfeReq(http.MethodGet, "/workspaces/{ws}", "")},
		{"workspace by name", false, personLock, tfeReq(http.MethodGet, "/organizations/acme/workspaces/web", "")},
		{"current state version", false, noPrep, tfeReq(http.MethodGet, "/workspaces/{ws}/current-state-version", "")},
		{"state versions", false, noPrep, tfeReq(http.MethodGet, list, "")},
		{"state at a time", false, noPrep, func(e gateEnv) gateReq {
			return tfeReq(http.MethodGet, "/workspaces/{ws}/state-at/"+atNow(e), "")(e)
		}},
		{"held lock", false, personLock, tfeReq(http.MethodPost, "/workspaces/{ws}/actions/lock", `{"reason":"x"}`)},
		{"backend held lock", false, personLock, tofu("LOCK", "web", `{"ID":"other"}`)},
		{"backend unlock of another lock", false, personLock, tofu("UNLOCK", "web", `{"ID":"other"}`)},
		{"backend write under another lock", false, personLock, tofu(http.MethodPost, "web?ID=other", gateState)},
		{
			"manual lock", false, personManualLock("opentofu:acme/web"),
			tfeReq(http.MethodPost, "/workspaces/{ws}/actions/lock", `{"reason":"x"}`),
		},
		{
			"backend manual lock", false, personManualLock("opentofu:acme/web"),
			tofu("LOCK", "web", `{"ID":"other"}`),
		},
		{"updates", true, version, func(gateEnv) gateReq { return stackReq(http.MethodGet, "/updates", "") }},
		{"stack at a time", true, version, func(e gateEnv) gateReq {
			return stackReq(http.MethodGet, "/state-at/"+atNow(e)+"/resources", "")
		}},
	}
}

// TestJobTokenStartMeetsAManualLockWithNoName starts an update of a stack that a
// person locked. The refusal for the job token has the reason of the lock and not
// the login of the person.
func TestJobTokenStartMeetsAManualLockWithNoName(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.bindJobToStack(t)
	e.setApplyPhase(t, "job-1")
	personManualLock("pulumi:acme/web/prod")(t, e)

	start := func(token string) string {
		status, body := e.send(t, token, stackReq(http.MethodPost, "/update", pulumiUpdateBody))

		var created struct {
			ID string `json:"updateID"`
		}
		if err := json.Unmarshal([]byte(body), &created); err != nil || status != http.StatusOK {
			t.Fatalf("create the update = %d %s, %v", status, body, err)
		}

		status, body = e.send(t, token, stackReq(http.MethodPost, "/update/"+created.ID, `{}`))
		if status != http.StatusConflict || !strings.Contains(body, "frozen") {
			t.Fatalf("start under the manual lock = %d %s, want 409 with the reason", status, body)
		}

		return body
	}

	if body := start(e.token); strings.Contains(body, personName) {
		t.Errorf("the answer to the job token names the person: %s", body)
	}

	if body := start(adminToken); !strings.Contains(body, personName) {
		t.Errorf("the answer to the person has no name, so this test proves nothing: %s", body)
	}
}

// pulumiUpdateBody is the body of the create of an update.
const pulumiUpdateBody = `{"name":"web","runtime":"go","config":{},"metadata":{"message":"","environment":{}}}`

// TestJobTokenReadsNoNameOfAPerson sends each request on the unit of the job that
// names who holds a lock or made a state. The answer to the job token, in each
// phase, never holds the login of the person. The same request of the person is
// the control: its answer holds the login.
func TestJobTokenReadsNoNameOfAPerson(t *testing.T) {
	t.Parallel()

	for _, tc := range nameRequests() {
		for phase, phaseName := range []string{"plan", "apply"} {
			t.Run(tc.name+"/"+phaseName, func(t *testing.T) {
				t.Parallel()

				e := setupJobTokenStateGate(t)
				if tc.stack {
					e.bindJobToStack(t)
				}

				e.setPhase(t, "job-1", phase)
				tc.prep(t, e)

				status, body := e.send(t, e.token, tc.req(e))
				if strings.Contains(body, personName) {
					t.Errorf("the answer to the job token names the person: %d %s", status, body)
				}

				status, body = e.send(t, adminToken, tc.req(e))
				if !strings.Contains(body, personName) {
					t.Errorf("the answer to the person has no name, so this case proves nothing: %d %s", status, body)
				}
			})
		}
	}
}

// TestJobTokenSeesTheJobOfALock takes the lock with the token of another job of
// the same person. The refusal names that job and not the person who started it.
func TestJobTokenSeesTheJobOfALock(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	other := e.addJobToken(t, "job-3")

	if status, body := e.send(t, other, tofuReq("LOCK", "web", `{"ID":"held"}`)); status != http.StatusOK {
		t.Fatalf("lock of the other job = %d %s, want 200", status, body)
	}

	for name, req := range map[string]gateReq{
		"backend":   tofuReq("LOCK", "web", `{"ID":"other"}`),
		"workspace": tfeReq(http.MethodGet, "/workspaces/{ws}", "")(e),
		"lock":      tfeReq(http.MethodPost, "/workspaces/{ws}/actions/lock", `{"reason":"x"}`)(e),
	} {
		status, body := e.send(t, e.token, req)
		if !strings.Contains(body, "job-3") || strings.Contains(body, "alice") {
			t.Errorf("%s: answer = %d %s, want job-3 and not its starter", name, status, body)
		}
	}
}

// TestJobTokenWritesUnderALockWithNoName sends the writes of a job on the workspace
// that a person locked. Each refusal says that another principal holds the lock and
// has no login.
func TestJobTokenWritesUnderALockWithNoName(t *testing.T) {
	t.Parallel()

	declare := `{"data":{"type":"state-versions","attributes":{"serial":2,"lineage":"l1",` +
		`"md5":"d41d8cd98f00b204e9800998ecf8427e"}}}`

	for name, tc := range map[string]struct {
		req  func(gateEnv) gateReq
		want int
	}{
		"declare": {req: tfeReq(http.MethodPost, "/workspaces/{ws}/state-versions", declare), want: http.StatusConflict},
		"unlock":  {req: tfeReq(http.MethodPost, "/workspaces/{ws}/actions/unlock", ""), want: http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := setupJobTokenStateGate(t)
			e.setApplyPhase(t, "job-1")
			personLock(t, e)

			status, body := e.send(t, e.token, tc.req(e))
			if tc.want == http.StatusForbidden && !strings.Contains(body, `"code":"access.denied"`) {
				t.Errorf("unlock refusal = %s, want access.denied", body)
			}

			if status != tc.want || !strings.Contains(body, "another-principal") ||
				strings.Contains(body, personName) {
				t.Errorf("answer = %d %s, want %d with another-principal and no login", status, body, tc.want)
			}
		})
	}
}

// TestJobTokenSeesTheJobOfAnUpdate reads the history of a stack with an update that
// a job made. The entry names the job and not the person who started it.
func TestJobTokenSeesTheJobOfAnUpdate(t *testing.T) {
	t.Parallel()

	e := setupJobTokenStateGate(t)
	e.bindJobToStack(t)
	e.setApplyPhase(t, "job-1")

	start := e.createdUpdate(t, e.token, "update")
	if status, body := e.send(t, e.token, stackReq(http.MethodPost, start, `{}`)); status != http.StatusOK {
		t.Fatalf("start the update of the job = %d %s, want 200", status, body)
	}

	status, body := e.send(t, e.token, stackReq(http.MethodGet, "/updates", ""))
	if !strings.Contains(body, `"requestedBy":"job-1"`) || strings.Contains(body, "alice") {
		t.Errorf("history = %d %s, want job-1 and not its starter", status, body)
	}
}
