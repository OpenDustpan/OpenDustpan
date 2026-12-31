package pulumi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/pulumi"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/gate"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/stack"
)

// createdUpdates returns the count of the updates in the store of f.
func createdUpdates(f updateFixture) int {
	f.mem.mu.Lock()
	defer f.mem.mu.Unlock()

	return len(f.mem.updates)
}

// runCreate sends one update create to the route kind with body, to a new
// handler with guard.
func runCreate(t *testing.T, guard stategate.Guard, kind, body string) routeRun {
	t.Helper()

	f := guardedFixture(t, guard)
	status, answer := f.doUpdate(t, accessRequest(http.MethodPost, "/api/stacks/acme/web/prod/"+kind, body))

	return routeRun{status: status, body: answer, wrote: createdUpdates(f) != 0, denied: deniedCount(f)}
}

// createRun returns the run of a guarded create route: a create with no dry
// run.
func createRun(kind string) func(*testing.T, stategate.Guard) routeRun {
	return func(t *testing.T, guard stategate.Guard) routeRun {
		t.Helper()

		return runCreate(t, guard, kind, `{"options":{"dryRun":false}}`)
	}
}

// refusal is the answer of a guard with a deny gate that matches each write.
func refusal() error {
	return &gate.RefusalError{Err: gate.ErrDenied, Record: "gdr-test", Messages: []string{"Frozen."}, Job: nil}
}

// TestUpdateCreateWarnGoesOn proves that a warning of a gate lets an update
// create go on.
func TestUpdateCreateWarnGoesOn(t *testing.T) {
	t.Parallel()

	guard := newStateGuard(gate.ResultWarn, nil)

	got := runCreate(t, guard, "update", `{}`)
	if got.status != http.StatusOK || !got.wrote || got.denied != 0 || len(guard.checks()) != 1 {
		t.Fatalf("run = %+v with %d checks, want 200, an update, no denied entry and one check",
			got, len(guard.checks()))
	}
}

// TestImportCommandHasTheKindApply sends the create of an update as the Pulumi
// CLI sends `pulumi import`, and with text that claims the kind import. The
// text of the client never changes the kind that a gate reads.
func TestImportCommandHasTheKindApply(t *testing.T) {
	t.Parallel()

	guard := newStateGuard(gate.ResultAllow, nil)
	f := guardedFixture(t, guard)

	req := accessRequest(http.MethodPost, "/api/stacks/acme/web/prod/update",
		`{"kind":"import","options":{"dryRun":false},"metadata":{"message":"import","environment":{"cmd":"import"}}}`)
	req.UserAgent = "pulumi-cli/1 (v3.282.0; linux; cmd=import)"

	if status, body := f.doUpdate(t, req); status != http.StatusOK {
		t.Fatalf("create = %d %s, want 200", status, body)
	}

	checks := guard.checks()
	if len(checks) != 1 || checks[0].Operation != gate.OperationApply {
		t.Fatalf("checks = %+v, want one with the kind %s", checks, gate.OperationApply)
	}
}

// TestPreviewAndDryRunMeetNoGate proves that a preview and a dry run of each
// kind ask no guard, also when a gate denies each write: they write no state.
func TestPreviewAndDryRunMeetNoGate(t *testing.T) {
	t.Parallel()

	const dryRun = `{"options":{"dryRun":true}}`

	for _, tc := range []struct{ name, kind, body string }{
		{"preview", "preview", `{}`},
		{"preview with an empty body", "preview", ""},
		{"preview with dry run", "preview", dryRun},
		{"dry run of an update", "update", dryRun},
		{"dry run of a refresh", "refresh", dryRun},
		{"dry run of a destroy", "destroy", dryRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			guard := newStateGuard("", refusal())

			got := runCreate(t, guard, tc.kind, tc.body)
			if got.status != http.StatusOK || !got.wrote || got.denied != 0 || len(guard.checks()) != 0 {
				t.Fatalf("run = %+v with %d checks, want 200, an update, no denied entry and no check",
					got, len(guard.checks()))
			}
		})
	}
}

// TestUpdateCreateReadsDryRunStrictly sends create bodies that hide or repeat
// the option dryRun. The gate and the stored update read the same value, so a
// body that meets no gate gives an update that is a dry run, and each other
// body meets the gate or is refused as not valid.
func TestUpdateCreateReadsDryRunStrictly(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"empty body", "", http.StatusForbidden},
		{"no options", `{}`, http.StatusForbidden},
		{"null options", `{"options":null}`, http.StatusForbidden},
		{"null value", `{"options":{"dryRun":null}}`, http.StatusForbidden},
		{"at the top level", `{"dryRun":true}`, http.StatusForbidden},
		{"true and then false", `{"options":{"dryRun":true,"dryRun":false}}`, http.StatusForbidden},
		{"false and then true", `{"options":{"dryRun":false,"dryRun":true}}`, http.StatusOK},
		{"text", `{"options":{"dryRun":"true"}}`, http.StatusBadRequest},
		{"number", `{"options":{"dryRun":1}}`, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			f := guardedFixture(t, newStateGuard("", refusal()))

			status, body := f.doUpdate(t, accessRequest(http.MethodPost, "/api/stacks/acme/web/prod/update", tc.body))
			if status != tc.status {
				t.Fatalf("create = %d %s, want %d", status, body, tc.status)
			}

			f.mem.mu.Lock()
			defer f.mem.mu.Unlock()

			for id := range f.mem.updates {
				if f.mem.updates[id].Mutates() {
					t.Errorf("the update %s met no gate and may write state", id)
				}
			}

			if (len(f.mem.updates) != 0) != (tc.status == http.StatusOK) {
				t.Errorf("updates = %d after the status %d", len(f.mem.updates), status)
			}
		})
	}
}

// TestUnknownUpdateKindRefuses calls the create handler directly with kinds
// that have no operation kind at the gates, as if the route table had a new
// row. The handler refuses the create, also for a dry run and also when the
// guard allows each write, and writes the denied entry.
func TestUnknownUpdateKindRefuses(t *testing.T) {
	t.Parallel()

	for _, kind := range []stack.UpdateKind{
		"", "Update", "up", stack.KindImport, stack.KindResourceImport, stack.KindRestore,
	} {
		for _, body := range []string{`{}`, `{"options":{"dryRun":true}}`} {
			t.Run(string(kind)+" "+body, func(t *testing.T) {
				t.Parallel()

				checkUnknownKind(t, kind, body)
			})
		}
	}
}

// checkUnknownKind sends one create of kind to the create handler and checks
// the refusal.
func checkUnknownKind(t *testing.T, kind stack.UpdateKind, body string) {
	t.Helper()

	guard := newStateGuard(gate.ResultAllow, nil)
	f := guardedFixture(t, guard)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))
	req.SetPathValue("namespace", "acme")
	req.SetPathValue("project", "web")
	req.SetPathValue("stack", "prod")

	rec := httptest.NewRecorder()
	pulumi.ServeCreateUpdate(f.handler, rec, req, kind)

	var e pulumiError
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}

	if rec.Code != http.StatusForbidden || e.Code != http.StatusForbidden || e.ErrorCode != "gate.unavailable" {
		t.Errorf("create of the kind %q = %d %+v, want 403 with gate.unavailable", kind, rec.Code, e)
	}

	if n := createdUpdates(f); n != 0 || deniedCount(f) != 1 || len(guard.checks()) != 0 {
		t.Errorf("updates = %d, denied entries = %d, checks = %d, want 0, 1 and 0",
			n, deniedCount(f), len(guard.checks()))
	}
}

// sendUpdate sends one request about an update of kind, and returns the answer.
type sendUpdate func(t *testing.T, f updateFixture, kind stack.UpdateKind) (int, string)

func sendCreate(t *testing.T, f updateFixture, kind stack.UpdateKind) (int, string) {
	t.Helper()

	return f.doUpdate(t, accessRequest(http.MethodPost, "/api/stacks/"+f.ref.String()+"/"+string(kind), `{}`))
}

// sendStart sends the start of an update that the job made before.
func sendStart(t *testing.T, f updateFixture, kind stack.UpdateKind) (int, string) {
	t.Helper()

	return sendStartWith(t, f, kind, "", "job-1")
}

// sendStartOf creates an update of the person creator and starts it as the
// caller of accessRequest.
func sendStartOf(t *testing.T, f updateFixture, creator string) (int, string) {
	t.Helper()

	return sendStartWith(t, f, stack.KindUpdate, creator, "")
}

func sendStartWith(t *testing.T, f updateFixture, kind stack.UpdateKind, creator, job string) (int, string) {
	t.Helper()
	ctx := t.Context()
	if job != "" {
		ctx = stack.WithJob(ctx, job)
	}
	plan := stack.Plan{
		Kind: kind, DryRun: false, CreatedBy: creator, RestoredFrom: 0, GitHead: "",
		GateBasis: "",
	}
	if creator != "" {
		plan = plan.WithCreatedByPrincipalID("prn-" + creator)
	}

	u, err := f.updates.Create(ctx, f.ref, plan)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	return f.doUpdate(t, accessRequest(http.MethodPost, "/api/stacks/"+f.ref.String()+"/update/"+string(u.ID), `{}`))
}

// TestJobTokenUpdateActionReachesTheGates proves that the create and the start
// of an update with a job token ask the guard with the action unit:write, which
// selects the access limits, and that the denied audit entry names it.
func TestJobTokenUpdateActionReachesTheGates(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		send sendUpdate
		kind stack.UpdateKind
		op   gate.OperationKind
	}{
		"create update":  {send: sendCreate, kind: stack.KindUpdate, op: gate.OperationApply},
		"create refresh": {send: sendCreate, kind: stack.KindRefresh, op: gate.OperationRefresh},
		"create destroy": {send: sendCreate, kind: stack.KindDestroy, op: gate.OperationDestroy},
		"start update":   {send: sendStart, kind: stack.KindUpdate, op: gate.OperationApply},
		"start refresh":  {send: sendStart, kind: stack.KindRefresh, op: gate.OperationRefresh},
		"start destroy":  {send: sendStart, kind: stack.KindDestroy, op: gate.OperationDestroy},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			guard := newStateGuard("", refusal())
			f := jobFixture(t, guard)

			if status, body := tc.send(t, f, tc.kind); status != http.StatusForbidden {
				t.Fatalf("answer = %d %s, want 403", status, body)
			}

			checks := guard.checks()
			if len(checks) != 1 || checks[0].Action != identity.ActionUnitWrite || checks[0].Operation != tc.op {
				t.Errorf("checks = %+v, want one of %s %s", checks, identity.ActionUnitWrite, tc.op)
			}

			if got := deniedActions(f); !slices.Equal(got, []string{string(identity.ActionUnitWrite)}) {
				t.Errorf("denied entries = %q, want one of %s", got, identity.ActionUnitWrite)
			}
		})
	}
}

// TestInconsistentJobTokenIsRefused gives a principal with only one of the two
// marks of a job token. The create and the start refuse it, also for a preview,
// although the authorization and the guard allow each write.
func TestInconsistentJobTokenIsRefused(t *testing.T) {
	t.Parallel()

	const token, access = identity.CredentialJobToken, identity.CredentialAccessToken

	for name, tc := range map[string]struct {
		credential identity.Credential
		job        string
		send       sendUpdate
		kind       stack.UpdateKind
		// updates is the count of the updates in the store after the request.
		updates int
	}{
		"no job, create update":        {token, "", sendCreate, stack.KindUpdate, 0},
		"no job, create preview":       {token, "", sendCreate, stack.KindPreview, 0},
		"no job, start update":         {token, "", sendStart, stack.KindUpdate, 1},
		"no job, start preview":        {token, "", sendStart, stack.KindPreview, 1},
		"access token, create update":  {access, "job-1", sendCreate, stack.KindUpdate, 0},
		"access token, create preview": {access, "job-1", sendCreate, stack.KindPreview, 0},
		"access token, start update":   {access, "job-1", sendStart, stack.KindUpdate, 1},
		"access token, start preview":  {access, "job-1", sendStart, stack.KindPreview, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			guard := newStateGuard(gate.ResultAllow, nil)
			f := claimFixture(t, guard, tc.credential, tc.job)

			status, body := tc.send(t, f, tc.kind)
			if status != http.StatusForbidden || strings.Contains(body, `"token"`) || len(guard.checks()) != 0 {
				t.Errorf("answer = %d %s, want 403 with no lease and no check", status, body)
			}

			if n := createdUpdates(f); n != tc.updates || deniedCount(f) != 1 {
				t.Errorf("updates = %d, denied entries = %d, want %d and one", n, deniedCount(f), tc.updates)
			}
		})
	}
}

// deniedActions returns the action of each denied audit entry.
func deniedActions(f updateFixture) []string {
	f.audit.mu.Lock()
	defer f.audit.mu.Unlock()

	var out []string

	for i := range f.audit.entries {
		if f.audit.entries[i].Outcome == audit.OutcomeDenied {
			out = append(out, f.audit.entries[i].Action)
		}
	}

	return out
}
