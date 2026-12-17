package server_test

import (
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestGateConfigRefusedWriteWritesAuditEntry sends hostile writes to the gate
// configuration routes. Each refusal must write one denied entry with the
// caller, the object and the error code. The test fails when the audit
// wrapper of the write routes is removed.
func TestGateConfigRefusedWriteWritesAuditEntry(t *testing.T) {
	t.Parallel()

	def := gateBase + "acme" + gateDefault
	rule := gateBase + "acme" + gateRulesURL + "/ops"

	tests := []struct {
		name   string
		method string
		target string
		body   string
		code   string
	}{
		{
			"missing approver user", http.MethodPut, def, `{"count":1,"approvers":{"users":["nouser"]}}`,
			errcode.GateApproversUserMissing,
		},
		{
			"missing approver group", http.MethodPut, def, `{"count":1,"approvers":{"groups":["nogroup"]}}`,
			errcode.GateApproversGroupMissing,
		},
		{
			"missing approver user in a rule", http.MethodPut, rule, `{"count":1,"approvers":{"users":["nouser"]}}`,
			errcode.GateApproversUserMissing,
		},
		{
			"malformed approver user name", http.MethodPut, def, `{"count":1,"approvers":{"users":["al\u0001ice"]}}`,
			errcode.GateApproversUserInvalid,
		},
		{
			"malformed group name", http.MethodPut, def, `{"count":1,"approvers":{"groups":["<b>x</b>"]}}`,
			errcode.GateApproversGroupInvalid,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			st, h := newGateHandler(t, principalReaderGates())

			rec := serveGate(t, h, gateCall{tt.method, tt.target, tt.body, ""})
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422: %s", rec.Code, rec.Body.String())
			}

			checkDeniedGateEntry(t, listNamespaceEntries(t, st, "acme"), tt.code)
		})
	}
}

// checkDeniedGateEntry fails the test unless entries hold exactly one denied
// entry, with the code as its reason, a subject, an object, the manage action
// and a time.
func checkDeniedGateEntry(t *testing.T, entries []audit.Entry, code string) {
	t.Helper()

	var got []audit.Entry

	for i := range entries {
		if entries[i].Outcome == audit.OutcomeDenied {
			got = append(got, entries[i])
		}
	}

	if len(got) != 1 {
		t.Fatalf("denied entries = %d, want 1: %+v", len(got), got)
	}

	e := got[0]
	if e.Reason != code || e.Subject == "" || e.Object == "" ||
		e.Action != string(identity.ActionNamespaceManageGates) || e.At.IsZero() {
		t.Fatalf("entry = %+v, want reason %q, a subject, an object, the manage action and a time", e, code)
	}
}
