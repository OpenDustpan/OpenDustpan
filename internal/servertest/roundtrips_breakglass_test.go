package servertest_test

import (
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/stategate"
)

// rtPerson is the person of the break-glass flows: a console session with a
// fresh sign-in, and a personal token for the tool.
type rtPerson struct {
	cookie, csrf, token string
}

// recordInAnswer finds the ID of a decision record in the text of a refusal.
var recordInAnswer = regexp.MustCompile(`gdr-[a-z0-9]{20}`)

// sendWith sends a request with the headers header and fails the test when the
// status is not want.
func (h *rtHarness) sendWith(method, path, body string, header map[string]string, want int) string {
	h.t.Helper()

	answer, _ := h.exchange(method, path, body, header, want)

	return answer
}

// exchange is sendWith, and it returns the cookies of the answer too.
func (h *rtHarness) exchange(
	method, path, body string, header map[string]string, want int,
) (string, []*http.Cookie) {
	h.t.Helper()

	req, err := http.NewRequestWithContext(h.t.Context(), method, h.cluster.URL(0)+path, strings.NewReader(body))
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}

	for name, value := range header {
		req.Header.Set(name, value)
	}

	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}

	data, readErr := io.ReadAll(resp.Body)
	if closeErr := resp.Body.Close(); closeErr != nil || readErr != nil {
		h.t.Fatalf("read answer of %s %s: %v %v", method, path, readErr, closeErr)
	}

	if resp.StatusCode != want {
		h.t.Fatalf("%s %s = %d %s, want %d", method, path, resp.StatusCode, data, want)
	}

	return string(data), resp.Cookies()
}

// asPerson sends a request with the console session of the person.
func (h *rtHarness) asPerson(method, path, body string, want int) string {
	h.t.Helper()

	return h.sendWith(method, path, body, map[string]string{
		"Cookie": h.person.cookie, "X-Dustpan-Csrf": h.person.csrf, "Sec-Fetch-Site": "same-origin",
	}, want)
}

// lockAsPerson locks the workspace with the token of the person, and with the
// pass when it is not empty.
func (h *rtHarness) lockAsPerson(pass string, want int) string {
	h.t.Helper()

	header := map[string]string{"Authorization": "Bearer " + h.person.token}
	if pass != "" {
		header[stategate.BreakGlassHeader] = pass
	}

	return h.sendWith(http.MethodPost, "/api/v2/workspaces/"+h.workspace+"/actions/lock",
		`{"data":{"attributes":{"reason":"round trips"}}}`, header, want)
}

// ensureBreakGlassPerson makes, one time, the person of the break-glass flows
// and a gate of the namespace that fails at each evaluation.
func (h *rtHarness) ensureBreakGlassPerson() {
	h.t.Helper()

	if h.person != nil {
		return
	}

	var role, token struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}

	h.decode(h.call(http.MethodPost, "/api/server/roles",
		`{"name":"round-trips-gate-breaker","actions":["namespace:break-gate-error"]}`, http.StatusCreated), &role)

	h.person = &rtPerson{cookie: "", csrf: "", token: ""}
	person := h.signInPerson()

	for _, id := range []string{"admin", role.ID} {
		h.call(http.MethodPost, "/api/server/namespaces/acme/grants",
			`{"subject":"principal:`+person+`","role":"`+id+`"}`, http.StatusCreated)
	}

	h.decode(h.asPerson(http.MethodPost, "/api/dustpan/v1/me/tokens", `{"name":"tool"}`, http.StatusCreated), &token)
	h.person.token = token.Secret

	h.asPerson(http.MethodPut, "/api/dustpan/v1/namespaces/acme/gates/broken",
		`{"decisionPoint":"state.write",`+
			`"condition":"context.operation.kind == \"lock\" && 9223372036854775807 + 1 > 0",`+
			`"outcome":"deny","message":"No writes","mode":"enforce"}`, http.StatusOK)
}

// signInPerson makes a local user, signs it in with its password as a browser
// does, and returns its principal ID. The session has a fresh sign-in.
func (h *rtHarness) signInPerson() string {
	h.t.Helper()

	var user struct {
		Principal string `json:"principal"`
		SetUpCode string `json:"setUpCode"`
	}

	h.decode(h.call(http.MethodPost, "/api/dustpan/v1/local-users",
		`{"userName":"gwen","displayName":"Gwen","reason":"round trips"}`, http.StatusCreated), &user)

	password := strings.Repeat("round trips ", 2)
	browser := map[string]string{"Sec-Fetch-Site": "same-origin"}

	h.sendWith(http.MethodPost, "/api/dustpan/v1/local-users/redeem",
		`{"oneTimeCode":"`+user.SetUpCode+`","password":"`+password+`"}`, browser, http.StatusNoContent)

	_, cookies := h.exchange(http.MethodPost, "/api/dustpan/v1/sign-in/password",
		`{"userName":"gwen","password":"`+password+`"}`, browser, http.StatusNoContent)

	pairs := make([]string, 0, len(cookies))
	for _, c := range cookies {
		pairs = append(pairs, c.Name+"="+c.Value)
	}

	h.person.cookie = strings.Join(pairs, "; ")

	var current struct {
		CSRF string `json:"csrfToken"`
	}

	h.decode(h.asPerson(http.MethodGet, "/api/server/session", "", http.StatusOK), &current)
	h.person.csrf = current.CSRF

	return user.Principal
}

// refusedLock locks the workspace under the gate in error and returns the ID
// of the decision record of the refusal.
func (h *rtHarness) refusedLock() string {
	h.t.Helper()

	answer := h.lockAsPerson("", http.StatusForbidden)

	record := recordInAnswer.FindString(answer)
	if record == "" {
		h.t.Fatalf("refusal = %s, want the ID of the decision record", answer)
	}

	return record
}

// issuePass gets a pass for record with the console session of the person.
func (h *rtHarness) issuePass(record string) string {
	h.t.Helper()

	var pass struct {
		ID string `json:"id"`
	}

	h.decode(h.asPerson(http.MethodPost, "/api/dustpan/v1/namespaces/acme/decision-records/"+record+"/break-glass",
		`{"reason":"round trips"}`, http.StatusCreated), &pass)

	return pass.ID
}

// unlockAsPerson ends the lock of the person.
func (h *rtHarness) unlockAsPerson() {
	h.t.Helper()

	h.sendWith(http.MethodPost, "/api/v2/workspaces/"+h.workspace+"/actions/unlock", "",
		map[string]string{"Authorization": "Bearer " + h.person.token}, http.StatusOK)
}

// breakGlassFlows returns the flows of the break-glass of a gate in error and
// their budgets. Each budget was set from a run on PostgreSQL; lower it when the
// count drops. The issue checks grants on the route and again at the point
// of use. Rechecking the session and grants after the body adds 10 trips
// to the issue, including the read of the first access limit.
// Rechecking the token on the lock adds 2 trips on balance. The route also checks
// the address of the client before them, which reads the grants of the caller
// and its principal, 2 round trips. The store also reads the decision record in
// the transaction of the issue, for the one-pass rule and its age, 1 round
// trip. The lock uses the pass and writes the override entry in one
// transaction.
func breakGlassFlows() []requestFlow {
	return []requestFlow{
		{"break-glass pass issue", 45 + limitExistsReadTrips, func(h *rtHarness) {
			h.ensureBreakGlassPerson()
			record := h.refusedLock()
			h.measure(func() { h.issuePass(record) })
		}},
		{"lock with a break-glass pass", 70, func(h *rtHarness) {
			h.ensureBreakGlassPerson()
			pass := h.issuePass(h.refusedLock())
			h.measure(func() { h.lockAsPerson(pass, http.StatusOK) })
			h.unlockAsPerson()
		}},
	}
}

// TestBreakGlassFlowsAreMeasured checks that the budget test runs the flows of
// the break-glass.
func TestBreakGlassFlowsAreMeasured(t *testing.T) {
	t.Parallel()

	names := map[string]bool{}
	for _, flow := range requestFlows() {
		names[flow.name] = true
	}

	for _, flow := range breakGlassFlows() {
		if !names[flow.name] {
			t.Errorf("the budget test does not run the flow %q", flow.name)
		}
	}
}
