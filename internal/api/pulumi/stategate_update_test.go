package pulumi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/api/pulumi"
	"opendustpan.org/opendustpan/internal/api/stategate"
	"opendustpan.org/opendustpan/pkg/gate"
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

	got := createRun("update")(t, guard)
	if got.status != http.StatusOK || !got.wrote || got.denied != 0 || len(guard.checks()) != 1 {
		t.Fatalf("run = %+v with %d checks, want 200, an update, no denied entry and one check",
			got, len(guard.checks()))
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
