package sqlite

import (
	"path/filepath"
	"testing"

	"opendustpan.org/opendustpan/internal/store/jobstore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
)

// TestUploadOwnerLocksOutTheRestoreSwap proves that a restore cannot swap the
// database during the transaction of an attempt.
func TestUploadOwnerLocksOutTheRestoreSwap(t *testing.T) {
	t.Parallel()

	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "dustpan.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := s.Close(); closeErr != nil {
			t.Errorf("close store: %v", closeErr)
		}
	})

	w := toolLockUnderNamespaceLock(t, s)

	ns, err := s.GetNamespace(t.Context(), w.Ref.Namespace)
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}

	swapCanStart := func() bool {
		free := s.mu.TryLock()
		if free {
			s.mu.Unlock()
		}

		return free
	}

	owner := jobstore.UploadOwner{NamespaceID: ns.ID, WorkspaceID: w.ID, AttemptID: "upload-aaaaaaaaaaaaaaaaaaaa"}
	during := true

	err = s.withUploadOwner(t.Context(), ns.Fence(), owner, func(*db.Queries) error {
		during = swapCanStart()

		return nil
	})
	if err != nil {
		t.Fatalf("transaction of the owner: %v", err)
	}

	if during {
		t.Error("a restore can swap the database during the transaction")
	}

	if !swapCanStart() {
		t.Error("the transaction keeps the lock after its end")
	}
}
