package notifications_test

import (
	"database/sql"
	"net/http"
	"strings"
	"testing"

	_ "github.com/ncruces/go-sqlite3/driver"
)

// TestRecreatedNamespaceListsNoSinks proves that the API resolves the
// namespace ID before it lists: a namespace deleted and made again under the
// same name reaches none of the sinks of the old namespace. The guard under
// test is the ID of the scope in the list path. Resolve the scope by name
// instead and this test fails: "sinks of the new namespace = ... want none".
func TestRecreatedNamespaceListsNoSinks(t *testing.T) {
	t.Parallel()

	f := newFixture(t)

	created := f.do(t, send("admin", http.MethodPost, base, webhookBody(t, "Ops")))
	wantCode(t, "create", created, http.StatusCreated)

	db, err := sql.Open("sqlite3", "file:"+f.path+"?_pragma=foreign_keys(off)")
	if err != nil {
		t.Fatalf("open the store file: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("close the store file: %v", closeErr)
		}
	})

	if _, err := db.ExecContext(t.Context(), `DELETE FROM namespaces WHERE name = 'acme'`); err != nil {
		t.Fatalf("delete the namespace: %v", err)
	}

	if _, err := f.namespaces.Create(t.Context(), "acme"); err != nil {
		t.Fatalf("create the namespace again: %v", err)
	}

	sinks := f.do(t, get("admin", base))
	wantCode(t, "list the sinks of the new namespace", sinks, http.StatusOK)

	if !strings.Contains(sinks.body, `"sinks":[]`) {
		t.Fatalf("sinks of the new namespace = %s, want none", sinks.body)
	}

	subs := f.do(t, get("admin", subscriptionsBase))
	wantCode(t, "list the subscriptions of the new namespace", subs, http.StatusOK)

	if !strings.Contains(subs.body, `"subscriptions":[]`) {
		t.Fatalf("subscriptions of the new namespace = %s, want none", subs.body)
	}
}
