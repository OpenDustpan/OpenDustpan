package runnerpools_test

import (
	"net/http"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// TestPoolPodCheck proves that the API shows the effective pod check of a
// pool, takes strict on a create and an update, refuses an unknown value,
// and writes the old and the new value in the audit entry of an update.
func TestPoolPodCheck(t *testing.T) {
	t.Parallel()

	e := newEnv(t)
	pool := e.createPool()
	path := poolsPath + "/" + pool

	status, body := e.admin(http.MethodGet, path, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"podCheck":"designed"`) {
		t.Fatalf("get = %d %s, want 200 with the effective pod check designed", status, body)
	}

	status, body = e.admin(http.MethodGet, poolsPath, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"podCheck":"designed"`) {
		t.Fatalf("list = %d %s, want 200 with the effective pod check designed", status, body)
	}

	status, body = e.admin(http.MethodPost, poolsPath,
		map[string]any{"name": "strict", "purpose": "jobs", "podCheck": "strict"})
	if status != http.StatusCreated || !strings.Contains(string(body), `"podCheck":"strict"`) {
		t.Fatalf("create strict = %d %s, want 201 with the pod check strict", status, body)
	}

	status, body = e.admin(http.MethodPatch, path, map[string]any{"podCheck": "strict"})
	if status != http.StatusOK || !strings.Contains(string(body), `"podCheck":"strict"`) {
		t.Fatalf("patch strict = %d %s, want 200 with the pod check strict", status, body)
	}

	checkPodCheckRefusals(t, e, path)

	if !e.hasChange("podCheck", "designed", "strict") {
		t.Error("audit log has no change of podCheck from designed to strict")
	}
}

// checkPodCheckRefusals proves that a patch and a create with an unknown pod
// check answer 400 and change nothing.
func checkPodCheckRefusals(t *testing.T, e *env, path string) {
	t.Helper()

	for _, bad := range []map[string]any{{"podCheck": "lenient"}, {"podCheck": "Strict"}, {"podCheck": "strict "}} {
		if status, body := e.admin(http.MethodPatch, path, bad); status != http.StatusBadRequest ||
			!strings.Contains(string(body), "podCheck: use designed or strict.") {
			t.Errorf("patch %v = %d %s, want 400 with the field podCheck", bad, status, body)
		}
	}

	status, body := e.admin(http.MethodPost, poolsPath,
		map[string]any{"name": "lenient", "purpose": "jobs", "podCheck": "lenient"})
	if status != http.StatusBadRequest || !strings.Contains(string(body), "podCheck: use designed or strict.") {
		t.Fatalf("create lenient = %d %s, want 400 with the field podCheck", status, body)
	}

	status, body = e.admin(http.MethodGet, path, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"podCheck":"strict"`) {
		t.Fatalf("get after a refused patch = %d %s, want the pod check strict", status, body)
	}
}

// hasChange reports whether an audit entry of acme holds the change key from
// old to next.
func (e *env) hasChange(key, old, next string) bool {
	e.t.Helper()

	listing, err := e.store.audit.List(e.t.Context(), "acme", audit.Page{Size: audit.MaxPageSize, Before: 0})
	if err != nil {
		e.t.Fatalf("list audit: %v", err)
	}

	for i := range listing.Entries {
		for _, c := range listing.Entries[i].Changes {
			if c.Key == key && c.Old != nil && *c.Old == old && c.New == next {
				return true
			}
		}
	}

	return false
}
