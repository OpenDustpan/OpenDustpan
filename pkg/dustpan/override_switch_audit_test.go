package dustpan_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// switchRoute is one route that changes override switches, with the bodies of
// a change and the entry that the change writes.
type switchRoute struct {
	path   string
	on     string
	off    string
	action string
	object string
}

// switchChange is one change of an entry in the answer of the audit route.
type switchChange struct {
	Old *string `json:"old"`
	Key string  `json:"key"`
	New string  `json:"new"`
}

// switchEntry is the part of an entry in the answer of the audit route that
// the tests of the override switches read.
type switchEntry struct {
	Subject string         `json:"subject"`
	Action  string         `json:"action"`
	Object  string         `json:"object"`
	Kind    audit.Kind     `json:"kind"`
	Outcome audit.Outcome  `json:"outcome"`
	Changes []switchChange `json:"changes"`
}

// TestOverrideSwitchesWriteAnAuditEntry changes the switches of a namespace and
// of a workspace through their routes. Each change writes one entry with the
// principal, the object and the old and the new values. A repeat and a refused
// body write none.
func TestOverrideSwitchesWriteAnAuditEntry(t *testing.T) {
	t.Parallel()

	f := newFixture(t)
	f.createNamespace(t, "acme", installationName)

	w := createWebWorkspace(t, f)

	routes := []switchRoute{
		{
			path:   "/api/dustpan/v1/namespaces/acme/override-switches",
			on:     `{"allowForcedWrites":true,"allowUnlockedWrites":false}`,
			off:    `{"allowForcedWrites":false,"allowUnlockedWrites":false}`,
			action: "namespace:set-overrides", object: "acme",
		},
		{
			path:   "/api/v2/workspaces/" + w.ID.String() + "/override-switches",
			on:     `{"allow-forced-writes":true,"allow-unlocked-writes":false}`,
			off:    `{"allow-forced-writes":false,"allow-unlocked-writes":false}`,
			action: "unit:set-overrides", object: "opentofu:acme/web",
		},
	}

	for _, route := range routes {
		for _, step := range []struct {
			body    string
			status  int
			entries int
		}{
			{body: route.on, status: http.StatusOK, entries: 1},
			{body: route.on, status: http.StatusOK, entries: 1},
			{body: `{}`, status: http.StatusBadRequest, entries: 1},
			{body: route.off, status: http.StatusOK, entries: 2},
		} {
			status, body := doWithAuth(t, f, authRequest{
				method: http.MethodPut, path: route.path, auth: "Bearer " + adminToken, body: step.body,
			})
			if status != step.status {
				t.Fatalf("PUT %s %s = %d, want %d: %s", route.path, step.body, status, step.status, body)
			}

			if got := switchEntries(t, f, route.action); len(got) != step.entries {
				t.Fatalf("entries of %s after %s = %+v, want %d", route.action, step.body, got, step.entries)
			}
		}

		// The list gives the newest entry first.
		entries := switchEntries(t, f, route.action)
		if len(entries) != 2 {
			t.Fatalf("entries of %s = %+v, want 2", route.action, entries)
		}

		checkForcedSwitchEntry(t, entries[1], route, "false", "true")
		checkForcedSwitchEntry(t, entries[0], route, "true", "false")
	}
}

// switchEntries returns the entries of the namespace acme with the action,
// newest first, as the audit route serves them.
func switchEntries(t *testing.T, f fixture, action string) []switchEntry {
	t.Helper()

	status, body := doWithAuth(t, f, authRequest{
		method: http.MethodGet, path: "/api/audit/entries?organization=acme&pageSize=100",
		auth: "Bearer " + adminToken, body: "",
	})
	if status != http.StatusOK {
		t.Fatalf("read the audit entries = %d: %s", status, body)
	}

	var doc struct {
		Entries []switchEntry `json:"entries"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("decode the audit entries: %v", err)
	}

	var found []switchEntry

	for i := range doc.Entries {
		if doc.Entries[i].Action == action {
			found = append(found, doc.Entries[i])
		}
	}

	return found
}

// checkForcedSwitchEntry checks who and what e names, and that it holds the
// change of the forced-write switch and the unchanged unlocked-write switch.
func checkForcedSwitchEntry(t *testing.T, e switchEntry, route switchRoute, from, to string) {
	t.Helper()

	if e.Subject != "admin" || e.Object != route.object || e.Kind != audit.KindChange ||
		e.Outcome != audit.OutcomeSuccess {
		t.Fatalf("entry = %+v, want a change of %s by admin", e, route.object)
	}

	want := map[string][2]string{
		audit.ChangeAllowForcedWrites:   {from, to},
		audit.ChangeAllowUnlockedWrites: {"false", "false"},
	}
	if len(e.Changes) != len(want) {
		t.Fatalf("changes = %+v, want both switches", e.Changes)
	}

	for _, c := range e.Changes {
		if c.Old == nil || want[c.Key] != [2]string{*c.Old, c.New} {
			t.Fatalf("change = %+v, want %s = %v", c, c.Key, want[c.Key])
		}
	}
}
