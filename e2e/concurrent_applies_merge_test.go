//go:build e2e

package e2e_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"opendustpan.org/opendustpan/e2e"
)

// Observe the request at the server. Keep credentials and upload paths out
// of failure messages. An empty header still counts as a header.
func observeMergeRequest(env *e2e.Env, method, path string, auth []string) func(*testing.T) {
	var seen atomic.Int32
	var invalid atomic.Bool
	env.Recorder.BeforeRequest(func(req *http.Request) {
		if req.Method != method || req.URL.Path != path {
			return
		}
		seen.Add(1)
		if req.URL.RawQuery != "" || !slices.Equal(req.Header.Values("Authorization"), auth) {
			invalid.Store(true)
		}
	})

	return func(t *testing.T) {
		t.Helper()
		env.Recorder.BeforeRequest(nil)
		if count := seen.Load(); count != 1 {
			t.Fatalf("state %s reached the server %d times, want 1", method, count)
		}
		if invalid.Load() {
			t.Fatalf("unexpected state %s credentials or query", method)
		}
	}
}

// Read both versions after the second commit. The first must still contain
// only the first change. The second must contain both changes.
func (m mergeRun) storedMerge(t *testing.T, id string, serial int64, names ...string) map[string]string {
	t.Helper()
	status, body, err := m.env.TFEStatusA(t.Context(), http.MethodGet, "/api/v2/state-versions/"+id+"/download", "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read stored merge returned %d", status)
	}
	var state struct {
		Serial int64 `json:"serial"`
	}
	if err := json.Unmarshal([]byte(body), &state); err != nil || state.Serial != serial {
		t.Fatalf("expected stored state with serial %d", serial)
	}
	return checkMergeResources(t, body, names...)
}

func (m mergeRun) currentSerial(t *testing.T, id string) int64 {
	t.Helper()
	path := "/api/v2/workspaces/" + m.ws + "/current-state-version"
	status, body, err := m.env.TFEStatusA(t.Context(), http.MethodGet, path, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("read current version returned %d", status)
	}
	var doc stateVersionReadDocument
	if err := json.Unmarshal([]byte(body), &doc); err != nil || doc.Data.ID != id ||
		doc.Data.Attributes.Status != "finalized" {
		t.Fatal("expected the published version to be current and finalized")
	}
	return doc.Data.Attributes.Serial
}
