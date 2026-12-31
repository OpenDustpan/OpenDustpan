package servertest_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
)

// updateGateText is the message of the gate of the update create test.
const updateGateText = "Updates are frozen for the test."

// overflowCondition is a condition that the engine cannot evaluate: the sum is
// over the largest number of the language when the state facts are not
// available, as they are for each update create.
const overflowCondition = `9223372036854775807 + (if context.state.available then 0 else 1) > 0`

// putUpdateGate saves a gate of the stack at state.write.
func (e rmGateEnv) putUpdateGate(condition string, outcome gate.Outcome, mode gate.Mode) {
	e.t.Helper()

	g := gate.Gate{
		Scope: e.scope, ID: "update-gate", Version: 0, DecisionPoint: gate.PointStateWrite,
		Condition: condition, Unless: "", Outcome: outcome, Message: updateGateText,
		Mode: mode, OnError: gate.OnErrorFail, Final: false,
		CheckedWith: gate.CheckedWith{Engine: "", Schema: gate.SchemaVersion{Subject: "", Major: 0, Minor: 0}},
		State:       "", Reads: nil,
	}

	if _, err := e.store.Gates().Put(e.t.Context(), g, 0, e.fence, configEntry()); err != nil {
		e.t.Fatalf("put gate: %v", err)
	}
}

// putReviewRule saves the approval rule review of the stack.
func (e rmGateEnv) putReviewRule() {
	e.t.Helper()

	rule := gate.ApprovalRule{
		Scope: e.scope, ID: "review", Version: 0,
		Approvers: gate.Approvers{
			MachineIDs: nil, HumansOnly: false,
			Groups: nil, GroupIDs: nil, Users: []string{"alice"}, UserIDs: []string{"prn-alice"},
			UnitOwners: false,
		},
		Count: 1, AuthorMayApprove: false, FreshAuth: gate.FreshAuth{Set: false, Seconds: 0}, Timeout: 0,
	}

	if _, err := e.store.ApprovalRules().Put(e.t.Context(), rule, 0, e.fence, configEntry()); err != nil {
		e.t.Fatalf("put approval rule: %v", err)
	}
}

// records returns the decision records of state.write in the namespace.
func (e rmGateEnv) records() []gate.Record {
	e.t.Helper()

	recs, err := e.store.Records().Query(e.t.Context(), "acme", gate.RecordQuery{
		Point: gate.PointStateWrite, Limit: 10,
		From: time.Date(2000, time.January, 1, 0, 0, 0, 0, time.UTC),
		To:   time.Date(3000, time.January, 1, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		e.t.Fatalf("decision records: %v", err)
	}

	return recs
}

// deniedWrites returns the reasons of the denied unit:write entries of the
// stack in the audit log.
func (e rmGateEnv) deniedWrites() []string {
	e.t.Helper()

	listing, err := e.store.List(e.t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		e.t.Fatalf("audit entries: %v", err)
	}

	var reasons []string

	for i := range listing.Entries {
		entry := &listing.Entries[i]
		if entry.Outcome == audit.OutcomeDenied && entry.Action == "unit:write" &&
			entry.Object == "pulumi:acme/web/dev" {
			reasons = append(reasons, entry.Reason)
		}
	}

	return reasons
}

// updateGateCase is one gate, and what an update create gives under it.
type updateGateCase struct {
	name      string
	route     string
	condition string
	outcome   gate.Outcome
	mode      gate.Mode
	// code is the error code of the refusal, or empty for a create that goes on.
	code   string
	text   string
	result gate.Result
	op     gate.OperationKind
	// matched and failed are the result of the gate in the decision record.
	matched, failed bool
}

func updateGateCases() []updateGateCase {
	apply := `context.operation.kind == "apply"`

	return []updateGateCase{
		{
			name: "deny an update", route: "update", condition: apply, outcome: gate.OutcomeDeny,
			mode: gate.ModeEnforce, code: "gate.denied", text: updateGateText, result: gate.ResultDeny,
			op: gate.OperationApply, matched: true, failed: false,
		},
		{
			name: "deny a refresh", route: "refresh", condition: `context.operation.kind == "refresh"`,
			outcome: gate.OutcomeDeny, mode: gate.ModeEnforce, code: "gate.denied", text: updateGateText,
			result: gate.ResultDeny, op: gate.OperationRefresh, matched: true, failed: false,
		},
		{
			name: "deny a destroy", route: "destroy", condition: `context.operation.kind == "destroy"`,
			outcome: gate.OutcomeDeny, mode: gate.ModeEnforce, code: "gate.denied", text: updateGateText,
			result: gate.ResultDeny, op: gate.OperationDestroy, matched: true, failed: false,
		},
		{
			name: "a deny of an update lets a destroy go on", route: "destroy", condition: apply,
			outcome: gate.OutcomeDeny, mode: gate.ModeEnforce, code: "", text: "", result: gate.ResultAllow,
			op: gate.OperationDestroy, matched: false, failed: false,
		},
		{
			name: "an approval outcome", route: "update", condition: apply, outcome: gate.ApprovalOutcome("review"),
			mode: gate.ModeEnforce, code: "gate.denied", text: "review", result: gate.ResultAwaitingApproval,
			op: gate.OperationApply, matched: true, failed: false,
		},
		{
			name: "a gate in error", route: "update", condition: overflowCondition, outcome: gate.OutcomeDeny,
			mode: gate.ModeEnforce, code: "gate.rule-failed", text: "", result: gate.ResultError,
			op: gate.OperationApply, matched: false, failed: true,
		},
		{
			name: "warn", route: "update", condition: apply, outcome: gate.OutcomeWarn, mode: gate.ModeEnforce,
			code: "", text: "", result: gate.ResultWarn, op: gate.OperationApply, matched: true, failed: false,
		},
		{
			name: "evaluate mode", route: "update", condition: apply, outcome: gate.OutcomeDeny,
			mode: gate.ModeEvaluate, code: "", text: "", result: gate.ResultAllow, op: gate.OperationApply,
			matched: true, failed: false,
		},
		{
			name: "evaluate mode with a gate in error", route: "update", condition: overflowCondition,
			outcome: gate.OutcomeDeny, mode: gate.ModeEvaluate, code: "", text: "", result: gate.ResultAllow,
			op: gate.OperationApply, matched: false, failed: true,
		},
	}
}

// TestPulumiUpdateCreateMeetsTheGate proves, on a real server, that the create
// of a Pulumi update, refresh or destroy meets the gates of state.write with
// its operation kind: each create writes one decision record, a refusal names
// the record, writes the denied audit entry and creates no update, and a
// warning or a gate in evaluate mode has no effect other than the record.
func TestPulumiUpdateCreateMeetsTheGate(t *testing.T) {
	t.Parallel()

	for _, tc := range updateGateCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			e := newRMGateEnv(t)
			e.putReviewRule()
			e.putUpdateGate(tc.condition, tc.outcome, tc.mode)

			// The preview of the CLI comes first. It meets no gate and writes
			// no record.
			send(t, e.c, request{
				server: 0, method: http.MethodPost, path: "/api/stacks/acme/web/dev/" + tc.route,
				body: `{"options":{"dryRun":true}}`, want: http.StatusOK,
			})

			if recs := e.records(); len(recs) != 0 {
				t.Fatalf("decision records after the dry run = %+v, want none", recs)
			}

			status, body := e.c.Do(t, 0, http.MethodPost, "/api/stacks/acme/web/dev/"+tc.route, `{}`)

			recs := e.records()
			if len(recs) != 1 {
				t.Fatalf("decision records = %+v, want one", recs)
			}

			checkUpdateRecord(t, tc, recs[0])
			e.checkCreateAnswer(tc, status, body, recs[0].ID)
		})
	}
}

// checkUpdateRecord checks the result, the operation kind and the gate result
// of the decision record rec of an update create.
func checkUpdateRecord(t *testing.T, tc updateGateCase, rec gate.Record) {
	t.Helper()

	if rec.Result != tc.result || len(rec.Units) != 1 || len(rec.Units[0].Gates) != 1 {
		t.Fatalf("decision record = %+v, want the result %s with one unit and one gate", rec, tc.result)
	}

	got := rec.Units[0].Gates[0]
	if op := rec.Units[0].Facts.Operation.Kind; op != tc.op || got.Matched != tc.matched || got.Error != tc.failed ||
		got.Mode != tc.mode {
		t.Fatalf("operation kind %s and gate %+v, want %s, matched %v, error %v and mode %s",
			op, got, tc.op, tc.matched, tc.failed, tc.mode)
	}
}

// createAnswer is the answer of an update create or of its refusal.
type createAnswer struct {
	UpdateID  string `json:"updateID"`
	Code      int    `json:"code"`
	Message   string `json:"message"`
	ErrorCode string `json:"errorCode"`
}

// checkCreateAnswer checks the answer of an update create against tc, and that
// the audit log holds a denied entry only for a refusal.
func (e rmGateEnv) checkCreateAnswer(tc updateGateCase, status int, body string, record gate.RecordID) {
	e.t.Helper()

	var answer createAnswer
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		e.t.Fatalf("decode %q: %v", body, err)
	}

	denied := e.deniedWrites()

	if tc.code == "" {
		if status != http.StatusOK || answer.UpdateID == "" || len(denied) != 0 {
			e.t.Fatalf(
				"create = %d %s with the denied entries %q, want 200 with an update and none",
				status,
				body,
				denied,
			)
		}

		return
	}

	want := createAnswer{UpdateID: "", Code: http.StatusForbidden, Message: answer.Message, ErrorCode: tc.code}
	if status != http.StatusForbidden || answer != want {
		e.t.Fatalf("create = %d %s, want 403 with %s and no update", status, body, tc.code)
	}

	for _, text := range []string{tc.text, "decision record " + string(record)} {
		if !strings.Contains(answer.Message, text) {
			e.t.Errorf("message = %q, want it to hold %q", answer.Message, text)
		}
	}

	if len(denied) != 1 || !strings.Contains(denied[0], tc.code) {
		e.t.Fatalf("denied entries = %q, want one with %s", denied, tc.code)
	}
}
