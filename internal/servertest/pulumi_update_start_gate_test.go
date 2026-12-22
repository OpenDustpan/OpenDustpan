package servertest_test

import (
	"encoding/json"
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

	id := e.createUpdate("update")
	e.putUpdateGate("", gate.OutcomeDeny, gate.ModeEnforce)

	status, body := e.startUpdate(id)
	if status != http.StatusForbidden || !strings.Contains(body, updateGateText) ||
		!strings.Contains(body, "gate.denied") {
		t.Fatalf("start = %d %s, want 403 with the message of the gate", status, body)
	}

	u, recs := e.update(id), e.records()
	if len(recs) != 2 ||
		!strings.Contains(body, string(recs[0].ID)) && !strings.Contains(body, string(recs[1].ID)) {
		t.Fatalf("decision records = %+v, want two, and the answer %s names one", recs, body)
	}

	if u.Status != stack.StatusCanceled || !u.StartedAt.IsZero() || !strings.Contains(u.EndReason, "gate.denied") {
		t.Fatalf("update = %+v, want canceled with the reason and never started", u)
	}

	if denied := e.deniedWrites(); len(denied) != 1 || !strings.Contains(denied[0], "gate.denied") {
		t.Fatalf("denied entries = %q, want one with gate.denied", denied)
	}

	e.checkEndIsFinal(id)
}

// checkEndIsFinal removes the gate. The refused update id does not start then,
// and a new update does.
func (e rmGateEnv) checkEndIsFinal(id stack.UpdateID) {
	e.t.Helper()

	ref := gate.ObjectRef{Scope: e.scope, ID: "update-gate", Version: 1}
	if err := e.store.Gates().Delete(e.t.Context(), ref, e.fence, configEntry()); err != nil {
		e.t.Fatalf("delete the gate: %v", err)
	}

	if status, body := e.startUpdate(id); status != http.StatusConflict || !strings.Contains(body, "gate.denied") {
		e.t.Fatalf("second start = %d %s, want 409 with the reason of the end", status, body)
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
