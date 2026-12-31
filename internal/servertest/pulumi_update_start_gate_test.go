package servertest_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/stack"
)

// devStack is the reference of the stack of rmGateEnv.
func devStack() stack.Ref {
	return stack.Ref{Namespace: "acme", Project: "web", Stack: "dev"}
}

// createUpdate creates an update of the stack and returns its ID.
func (e rmGateEnv) createUpdate(kind string) stack.UpdateID {
	e.t.Helper()

	status, body := e.c.Do(e.t, 0, http.MethodPost, "/api/stacks/acme/web/dev/"+kind, `{}`)

	var answer createAnswer
	if err := json.Unmarshal([]byte(body), &answer); err != nil || status != http.StatusOK || answer.UpdateID == "" {
		e.t.Fatalf("create %s = %d %s (%v), want an update", kind, status, body, err)
	}

	return stack.UpdateID(answer.UpdateID)
}

// startUpdate starts the update id and returns the status and the body. Each
// kind starts through the same route.
func (e rmGateEnv) startUpdate(id stack.UpdateID) (int, string) {
	e.t.Helper()

	return e.c.Do(e.t, 0, http.MethodPost, "/api/stacks/acme/web/dev/update/"+id.String(), `{}`)
}

// creatorCredential is the token and stable ID of one service principal.
type creatorCredential struct {
	token       string
	principalID string
}

// creatorToken makes a service principal with the admin role on the namespace
// and one personal token of it. The bootstrap token has no principal record,
// so an update that it creates has no stable creator ID.
func (e rmGateEnv) creatorToken() creatorCredential {
	e.t.Helper()

	status, body := e.c.Do(e.t, 0, http.MethodPost, "/api/server/principals",
		`{"subject":"pulumi-creator","kind":"service"}`)
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &created); err != nil || status != http.StatusCreated ||
		created.ID == "" {
		e.t.Fatalf("create principal = %d %s (%v), want an ID", status, body, err)
	}

	status, body = e.c.Do(e.t, 0, http.MethodPost, "/api/server/principals/"+created.ID+"/tokens",
		`{"name":"pulumi"}`)
	var token struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal([]byte(body), &token); err != nil || status != http.StatusCreated ||
		token.Secret == "" {
		e.t.Fatalf("create token = %d %s (%v), want a secret", status, body, err)
	}

	status, body = e.c.Do(e.t, 0, http.MethodPost, "/api/server/namespaces/acme/grants",
		`{"subject":"principal:`+created.ID+`","role":"admin"}`)
	if status != http.StatusCreated {
		e.t.Fatalf("grant the creator role = %d %s, want 201", status, body)
	}

	return creatorCredential{token: token.Secret, principalID: created.ID}
}

// createUpdateAs creates an update with token.
func (e rmGateEnv) createUpdateAs(token, kind string) stack.UpdateID {
	e.t.Helper()

	status, body := e.doAs(token, http.MethodPost, "/api/stacks/acme/web/dev/"+kind, `{}`)

	var answer createAnswer
	if err := json.Unmarshal([]byte(body), &answer); err != nil || status != http.StatusOK || answer.UpdateID == "" {
		e.t.Fatalf("create %s as creator = %d %s (%v), want an update", kind, status, body, err)
	}

	return stack.UpdateID(answer.UpdateID)
}

// startUpdateAs starts the update id with token.
func (e rmGateEnv) startUpdateAs(token string, id stack.UpdateID) (int, string) {
	e.t.Helper()

	return e.doAs(token, http.MethodPost, "/api/stacks/acme/web/dev/update/"+id.String(), `{}`)
}

// doAs sends one Pulumi request with the access token token.
func (e rmGateEnv) doAs(token, method, path, body string) (int, string) {
	e.t.Helper()

	req, err := http.NewRequestWithContext(e.t.Context(), method, e.c.URL(0)+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatalf("new request: %v", err)
	}

	req.Header.Set("Authorization", "token "+token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}

	data, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		e.t.Fatalf("read response: %v, close: %v", readErr, closeErr)
	}

	return resp.StatusCode, string(data)
}

// update reads the stored update id.
func (e rmGateEnv) update(id stack.UpdateID) stack.Update {
	e.t.Helper()

	u, err := e.store.GetUpdate(e.t.Context(), devStack(), id)
	if err != nil {
		e.t.Fatalf("read update %s: %v", id, err)
	}

	return u
}

// TestPulumiUpdateStartMeetsTheGate saves a gate between the create and the
// start of an update, on a real server.
func TestPulumiUpdateStartMeetsTheGate(t *testing.T) {
	t.Parallel()

	for name, check := range map[string]func(*testing.T, rmGateEnv){
		"no change writes no second record":                                startAfterNoChange,
		"a deny gate after the create ends the update":                     startUnderADenyGate,
		"a gate in evaluate mode writes a record and lets the start go on": startUnderAGateInEvaluateMode,
		"a preview starts under a deny gate":                               startOfAPreview,
		"an access limit refuses the start and leaves the update":          startUnderAnAccessLimit,
		"a creator with no stable ID does not end the update":              startUnderADenyGateWithoutStableCreator,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			check(t, newRMGateEnv(t))
		})
	}
}

func startAfterNoChange(t *testing.T, e rmGateEnv) {
	t.Helper()

	id := e.createUpdate("update")

	if u := e.update(id); u.GateBasis == "" {
		t.Fatal("the create stored no digest of its decision")
	}

	if status, body := e.startUpdate(id); status != http.StatusOK {
		t.Fatalf("start = %d %s, want 200", status, body)
	}

	if recs := e.records(); len(recs) != 1 {
		t.Fatalf("decision records = %d, want the one of the create", len(recs))
	}
}

func startUnderADenyGate(t *testing.T, e rmGateEnv) {
	t.Helper()

	cred := e.creatorToken()
	updateID := e.createUpdateAs(cred.token, "update")
	e.putUpdateGate("", gate.OutcomeDeny, gate.ModeEnforce)

	status, body := e.startUpdateAs(cred.token, updateID)
	e.checkDeniedStart(t, status, body)
	e.checkCancelledByCreator(updateID, cred.principalID)
	e.checkEndIsFinal(updateID)
}

// checkDeniedStart checks the answer of a start that a deny gate refused and
// the two decision records.
func (e rmGateEnv) checkDeniedStart(t *testing.T, status int, body string) {
	t.Helper()

	if status != http.StatusForbidden || !strings.Contains(body, updateGateText) ||
		!strings.Contains(body, "gate.denied") {
		t.Fatalf("start = %d %s, want 403 with the message of the gate", status, body)
	}

	recs := e.records()
	if len(recs) != 2 ||
		!strings.Contains(body, string(recs[0].ID)) && !strings.Contains(body, string(recs[1].ID)) {
		t.Fatalf("decision records = %+v, want two, and the answer %s names one", recs, body)
	}

	if denied := e.deniedWrites(); len(denied) != 1 || !strings.Contains(denied[0], "gate.denied") {
		t.Fatalf("denied entries = %q, want one with gate.denied", denied)
	}
}

// checkCancelledByCreator checks that the update ended as canceled by its
// stable creator identity and never started.
func (e rmGateEnv) checkCancelledByCreator(id stack.UpdateID, principalID string) {
	e.t.Helper()

	u := e.update(id)
	if u.CreatedByPrincipalID() != principalID {
		e.t.Fatalf("created by principal ID = %q, want %q", u.CreatedByPrincipalID(), principalID)
	}

	if u.Status != stack.StatusCanceled || !u.StartedAt.IsZero() || !strings.Contains(u.EndReason, "gate.denied") {
		e.t.Fatalf("update = %+v, want canceled with the reason and never started", u)
	}
}

// startUnderADenyGateWithoutStableCreator creates the update with the
// bootstrap token, which has no principal record. A gate denial leaves the
// update, because a subject alone is not a stable creator identity.
func startUnderADenyGateWithoutStableCreator(t *testing.T, e rmGateEnv) {
	t.Helper()

	id := e.createUpdate("update")
	if u := e.update(id); u.CreatedByPrincipalID() != "" {
		t.Fatalf("created by principal ID = %q, want none for the bootstrap token", u.CreatedByPrincipalID())
	}

	e.putUpdateGate("", gate.OutcomeDeny, gate.ModeEnforce)

	status, body := e.startUpdate(id)
	if status != http.StatusForbidden || !strings.Contains(body, "gate.denied") {
		t.Fatalf("start = %d %s, want 403 with gate.denied", status, body)
	}

	u := e.update(id)
	if u.Status != stack.StatusNotStarted || !u.StartedAt.IsZero() || u.EndReason != "" {
		t.Fatalf("update = %+v, want not started and unchanged", u)
	}
}

// checkEndIsFinal removes the gate. The refused update id does not start then,
// and a new update does.
func (e rmGateEnv) checkEndIsFinal(id stack.UpdateID) {
	e.t.Helper()

	ref := gate.ObjectRef{Scope: e.scope, ID: "update-gate", Version: 1}
	if err := e.store.Gates().Delete(e.t.Context(), ref, e.fence, configEntry()); err != nil {
		e.t.Fatalf("delete the gate: %v", err)
	}

	status, body := e.startUpdate(id)
	if status != http.StatusConflict || !strings.Contains(body, "gate.denied") ||
		!strings.Contains(body, "decision record gdr-") || !strings.Contains(body, "run the command again") {
		e.t.Fatalf("second start = %d %s, want 409 with the reason, the decision record and the command", status, body)
	}

	if status, body := e.startUpdate(e.createUpdate("update")); status != http.StatusOK {
		e.t.Fatalf("start of a new update = %d %s, want 200", status, body)
	}
}

func startUnderAGateInEvaluateMode(t *testing.T, e rmGateEnv) {
	t.Helper()

	id := e.createUpdate("destroy")
	e.putUpdateGate("", gate.OutcomeDeny, gate.ModeEvaluate)

	if status, body := e.startUpdate(id); status != http.StatusOK {
		t.Fatalf("start = %d %s, want 200", status, body)
	}

	if recs := e.records(); len(recs) != 2 {
		t.Fatalf("decision records = %d, want two", len(recs))
	}
}

func startOfAPreview(t *testing.T, e rmGateEnv) {
	t.Helper()

	id := e.createUpdate("preview")
	e.putUpdateGate("", gate.OutcomeDeny, gate.ModeEnforce)

	if status, body := e.startUpdate(id); status != http.StatusOK {
		t.Fatalf("start = %d %s, want 200", status, body)
	}
}

func startUnderAnAccessLimit(t *testing.T, e rmGateEnv) {
	t.Helper()

	id := e.createUpdate("update")

	l := gate.AccessLimit{
		Scope: e.scope, ID: "no-write", Version: 0,
		Policy: `forbid (principal, action == OpenDustpan::Action::"unit:write", resource);`,
	}
	if _, err := e.store.AccessLimits().Put(t.Context(), l, 0, e.fence, configEntry()); err != nil {
		t.Fatalf("put access limit: %v", err)
	}

	status, body := e.startUpdate(id)
	if status != http.StatusForbidden || !strings.Contains(body, "gate.limited") {
		t.Fatalf("start = %d %s, want 403 with gate.limited", status, body)
	}

	if u := e.update(id); u.Status != stack.StatusNotStarted {
		t.Fatalf("status = %s, want not started: a limit is about the caller", u.Status)
	}

	if denied := e.deniedWrites(); len(denied) != 1 || !strings.Contains(denied[0], "gate.limited") {
		t.Fatalf("denied entries = %q, want one with gate.limited", denied)
	}
}
