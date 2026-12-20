package server_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	apiserver "opendustpan.org/opendustpan/internal/api/server"
	"opendustpan.org/opendustpan/internal/errcode"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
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

// downGateStore is a gate configuration port whose write of an access limit
// fails with an error that is not a refusal, as a store that is down does.
type downGateStore struct {
	apiserver.GateConfig
}

func (downGateStore) PutAccessLimit(
	context.Context, gate.AccessLimit, int64, identity.Principal, audit.Entry,
) (gate.AccessLimit, error) {
	return gate.AccessLimit{}, errGateStoreDown
}

// errGateStoreDown is the error of downGateStore.
var errGateStoreDown = errors.New("gate store down")

// TestGateConfigFailedWriteWritesFailureEntry sends a valid write to a port
// that fails. The server answers 500 and writes one entry with the outcome
// failure and the manage action of the namespace.
func TestGateConfigFailedWriteWritesFailureEntry(t *testing.T) {
	t.Parallel()

	g := newGateEnvWrapped(t, adminGates(), false, func(inner apiserver.GateConfig) apiserver.GateConfig {
		return downGateStore{GateConfig: inner}
	})

	rec := serveGate(t, g, gateCall{
		http.MethodPut, gateBase + "acme/access-limits/ops", noWritesDoc, `"1"`,
	})
	wantStatus(t, rec, http.StatusInternalServerError)

	var got []audit.Entry

	for _, e := range listNamespaceEntries(t, g.env.store, "acme") {
		if e.Outcome != audit.OutcomeSuccess {
			got = append(got, e)
		}
	}

	if len(got) != 1 {
		t.Fatalf("refusal entries = %d, want 1: %+v", len(got), got)
	}

	e := got[0]
	if e.Outcome != audit.OutcomeFailure || e.Action != string(identity.ActionNamespaceManageGates) ||
		e.Reason == "" || strings.Contains(e.Reason, "down") || e.Subject == "" || e.At.IsZero() {
		t.Fatalf("entry = %+v, want a failure with the manage action and the error code as its reason", e)
	}
}

// TestGateConfigRefusedInstallationWriteAuditsTheInstallationAction sends a
// write with an ID that is not valid to the installation. The one denied entry
// carries installation:manage-gates and never a namespace action, and its
// reason is the error code, never the text of the request.
func TestGateConfigRefusedInstallationWriteAuditsTheInstallationAction(t *testing.T) {
	t.Parallel()

	g := newGateEnv(t, adminGatesAndInstallation())

	target := installationBase + "/access-limits/Bad%0Aevil"

	rec := serveGate(t, g, gateCall{http.MethodPut, target, `{"policy":"x"}`, ""})
	if rec.Code < http.StatusBadRequest || rec.Code >= http.StatusInternalServerError {
		t.Fatalf("status = %d, want 4xx: %s", rec.Code, rec.Body.String())
	}

	listing, err := g.env.store.List(t.Context(), audit.ServerScope, audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		t.Fatalf("list audit entries: %v", err)
	}

	var got []audit.Entry

	for _, e := range listing.Entries {
		if e.Outcome == audit.OutcomeDenied {
			got = append(got, e)
		}
	}

	if len(got) != 1 {
		t.Fatalf("denied entries = %d, want 1: %+v", len(got), got)
	}

	e := got[0]
	if e.Action != string(identity.ActionInstallationManageGates) || e.Reason == "" ||
		strings.ContainsAny(e.Reason, "\r\n") || strings.Contains(e.Reason, "evil") {
		t.Fatalf("entry = %+v, want installation:manage-gates and the error code as its reason", e)
	}
}
