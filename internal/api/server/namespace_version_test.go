package server_test

import (
	"database/sql"
	"net/http"
	"testing"

	"opendustpan.org/opendustpan/pkg/access"
	"opendustpan.org/opendustpan/pkg/identity"
)

// TestNamespaceCreateAfterARestore proves that the create route answers the
// failover version that the store wrote, after a restore raised the lowest one.
func TestNamespaceCreateAfterARestore(t *testing.T) {
	t.Parallel()

	f := newAccessFixture(t)
	f.seed(t, "site", access.RoleSiteAdministrator, identity.ServerObject())

	db, err := sql.Open("sqlite3", f.path)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := db.Close(); closeErr != nil {
			t.Errorf("close the database: %v", closeErr)
		}
	})

	if _, err = db.ExecContext(t.Context(), "UPDATE installation SET failover_version_floor = 5"); err != nil {
		t.Fatalf("raise the lowest failover version: %v", err)
	}

	var got struct {
		FailoverVersion int64 `json:"failoverVersion"`
	}

	f.as(t, "site", apiCall{http.MethodPost, "/api/server/namespaces", `{"name":"fresh"}`, http.StatusCreated}, &got)

	stored, err := f.store.GetNamespace(t.Context(), "fresh")
	if err != nil {
		t.Fatalf("get the namespace: %v", err)
	}

	if got.FailoverVersion != 5 || stored.FailoverVersion != 5 {
		t.Errorf("version = %d in the answer and %d in the store, want 5", got.FailoverVersion, stored.FailoverVersion)
	}
}
