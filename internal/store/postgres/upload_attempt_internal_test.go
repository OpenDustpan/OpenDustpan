package postgres

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// TestUploadOwnerLocksTheWorkspace proves that a soft delete cannot commit
// between the check of the workspace and the write of the attempt. Without the
// row lock, an attempt can be reserved in a deleted workspace.
func TestUploadOwnerLocksTheWorkspace(t *testing.T) {
	t.Parallel()

	s, ns := createLockSetup(t, "acme")
	w := newCreateLockWorkspace(ns.Name, "web")

	if err := s.CreateWorkspace(t.Context(), w, ns.Fence()); err != nil {
		t.Fatalf("create workspace: %v", err)
	}

	// An update of the row takes this lock. NOWAIT gives an error at once.
	tryUpdate := func() error {
		const query = "SELECT id FROM workspaces WHERE id = $1 FOR NO KEY UPDATE NOWAIT"

		if _, err := s.pool.Exec(t.Context(), query, w.ID.String()); err != nil {
			return fmt.Errorf("lock the workspace: %w", err)
		}

		return nil
	}

	owner := jobstore.UploadOwner{NamespaceID: ns.ID, WorkspaceID: w.ID, AttemptID: "upload-aaaaaaaaaaaaaaaaaaaa"}

	var during error

	err := s.withUploadOwner(t.Context(), ns.Fence(), owner, func(*db.Queries) error {
		during = tryUpdate()

		return nil
	})
	if err != nil {
		t.Fatalf("transaction of the owner: %v", err)
	}

	if pgErr, ok := errors.AsType[*pgconn.PgError](during); !ok || pgErr.Code != "55P03" {
		t.Errorf("update during the transaction = %v, want lock not available", during)
	}

	if err := tryUpdate(); err != nil {
		t.Errorf("update after the transaction = %v", err)
	}
}
