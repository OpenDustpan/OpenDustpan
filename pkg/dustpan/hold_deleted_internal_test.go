package dustpan

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"opendustpan.org/opendustpan/internal/changehold"
	"opendustpan.org/opendustpan/pkg/inventory"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/store/storetest"
	"opendustpan.org/opendustpan/pkg/workspace"
	"opendustpan.org/opendustpan/pkg/workspace/workspacetest"
)

type deletedHTTP struct {
	store   *BuiltinStore
	seed    func(string)
	handler http.Handler
}

func (d deletedHTTP) check(t *testing.T, ws workspace.Workspace, fence namespace.Fence) {
	t.Helper()
	st := d.store
	at := time.Date(2026, 12, 1, 13, 0, 0, 123000000, time.UTC)
	entry := storetest.ServerChange(at, "opentofu:acme/web")
	entry.Namespace, entry.Action = ws.Ref.Namespace, "unit:manage"
	deletion := inventory.Deletion{Entry: entry, PurgeAfter: at.Add(inventory.DeletedRetention)}
	if err := workspacetest.ForceDelete(t.Context(), st, ws.Ref, fence, deletion); err != nil {
		t.Fatal(err)
	}
	d.checkHeldRestore(t, ws.ID, at)
	// A normal delete refuses an open hold. Recreate a restored snapshot
	// with an unknown opening code on an already deleted workspace.
	d.seed(strings.NewReplacer("job-lost", "job-deleted", "op-lost", "op-deleted", "lease-ended", "future-code",
		"FROM inventory i", "FROM inventory_deleted i").Replace(seedHTTPHold))
	restore, ok := st.StorePorts.(workspace.DeletedStore)
	if !ok {
		t.Fatal("missing deleted workspace store")
	}
	entry.Action = "unit:restore"
	_, restoreErr := restore.RestoreWorkspace(t.Context(), ws.ID, "", fence, entry)
	if !errors.Is(restoreErr, changehold.ErrInvalid) {
		t.Fatalf("restore under hold: %v", restoreErr)
	}
	path := "/api/dustpan/v1/namespaces/acme/units/" + ws.ID.String() + "/change-hold"
	checkDeletedCalls(t, holdHTTPClient{handler: d.handler}, path, at)
	if _, err := restore.RestoreWorkspace(t.Context(), ws.ID, "", fence, entry); err != nil {
		t.Fatal(err)
	}
}

func checkDeletedCalls(t *testing.T, client holdHTTPClient, path string, at time.Time) {
	t.Helper()
	key := holdPersonalKey("a")
	query := "?deletedAt=" + at.Format(time.RFC3339Nano)
	body := strings.ReplaceAll(holdReleaseJSON, "job-lost", "job-deleted")
	client.call(t, path, key, "", 404)
	client.call(t, path+"/release", key, body, 404)
	client.call(t, path+"/release?deletedAt="+at.Add(time.Millisecond).Format(time.RFC3339Nano), key, body, 404)
	client.call(t, path+query, holdPersonalKey("b"), "", 404)
	data := client.call(t, path+query, key, "", 200)
	if !strings.Contains(data, `"deletedAt":"`+at.Format(time.RFC3339Nano)+`"`) {
		t.Fatal("missing deletion time")
	}
	if !strings.Contains(data, "job-deleted") || !strings.Contains(data, "unknown") ||
		strings.Contains(data, "future-code") {
		t.Fatalf("unexpected preview %s", data)
	}
	client.call(t, path+"/release"+query, key, body, 204)
}

// A change hold on a deleted unit prevents the inventory restore. Check
// the error through the mounted route, including the tool lifecycle wrapper.
// Release this hold before testing an opening with an unknown code.
func (d deletedHTTP) checkHeldRestore(t *testing.T, id workspace.ID, at time.Time) {
	t.Helper()
	d.seed(strings.NewReplacer("job-lost", "job-known", "op-lost", "op-known",
		"FROM inventory i", "FROM inventory_deleted i").Replace(seedHTTPHold))
	client := holdHTTPClient{handler: d.handler}
	key := holdPersonalKey("a")
	path := "/api/inventory/deleted-units/opentofu/" + id.String() + "/restore?organization=acme"
	data := client.call(t, path, key, `{}`, http.StatusConflict)
	var refusal struct {
		Code    string            `json:"errorCode"`
		Args    map[string]string `json:"errorArgs"`
		Message string            `json:"message"`
	}
	if err := json.Unmarshal([]byte(data), &refusal); err != nil {
		t.Fatal(err)
	}
	if refusal.Code != "change-hold.held" || refusal.Args["namespace"] != "acme" ||
		refusal.Args["unit"] != id.String() {
		t.Fatalf("unexpected restore refusal: %s", data)
	}
	command := "opendustpan units release-hold --namespace acme " + id.String() + " --reason TEXT --deleted-at TIME"
	if !strings.Contains(refusal.Message, command) || strings.Contains(data, "job-known") ||
		strings.Contains(data, "op-known") {
		t.Fatalf("unexpected restore guidance: %s", data)
	}
	release := "/api/dustpan/v1/namespaces/acme/units/" + id.String() + "/change-hold/release?deletedAt=" + at.Format(
		time.RFC3339Nano,
	)
	checkDeletedReplay(t, client, release, key)
}

// The first release consumes the hold. A second 204 must come from the
// stored answer, not a second attempt to release the now empty set.
func checkDeletedReplay(t *testing.T, client holdHTTPClient, url, token string) {
	t.Helper()
	body := strings.ReplaceAll(holdReleaseJSON, "job-lost", "job-known")
	for _, want := range []string{"", "true"} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "release-deleted")
		rec := httptest.NewRecorder()
		client.handler.ServeHTTP(rec, req)
		replay := rec.Header().Get("Idempotent-Replayed")
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 || replay != want {
			t.Fatalf("release status %d, replay %q, want empty 204 with replay %q", rec.Code, replay, want)
		}
	}
}
