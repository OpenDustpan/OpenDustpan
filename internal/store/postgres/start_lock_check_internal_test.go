package postgres

import (
	"errors"
	"testing"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/manuallock"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// TestStartLockCheckFailsClosedOnAStoreError proves that the manual lock check
// in the transaction of an update start refuses the start when it cannot read
// the manual locks. A check that cannot tell must not let the start pass, and
// its error is not a conflict of the stack.
func TestStartLockCheckFailsClosedOnAStoreError(t *testing.T) {
	t.Parallel()

	s := openToolLockCheckStore(t)
	w := toolLockUnderNamespaceLock(t, s)

	ns, err := s.GetNamespace(t.Context(), w.Ref.Namespace)
	if err != nil {
		t.Fatalf("read namespace: %v", err)
	}

	ref := stackUnderLock(t, s, ns)

	if checkErr := refuseStartUnderManualLock(t.Context(), s.queries, ref); !errors.Is(checkErr, manuallock.ErrLocked) {
		t.Fatalf("check under the namespace lock = %v, want manuallock.ErrLocked", checkErr)
	}

	if _, execErr := s.pool.Exec(t.Context(), "ALTER TABLE manual_locks RENAME TO manual_locks_gone"); execErr != nil {
		t.Fatalf("rename the table: %v", execErr)
	}

	err = refuseStartUnderManualLock(t.Context(), s.queries, ref)
	if err == nil || errors.Is(err, stack.ErrUpdateConflict) || errors.Is(err, manuallock.ErrLocked) {
		t.Fatalf("check with a failed read = %v, want the error of the read", err)
	}
}

// stackUnderLock makes the stack web/dev in ns and returns its reference.
func stackUnderLock(t *testing.T, s *Store, ns namespace.Namespace) stack.Ref {
	t.Helper()

	ref, err := stack.ParseRef(ns.Name.String(), "web", "dev")
	if err != nil {
		t.Fatalf("parse stack reference: %v", err)
	}

	st := stack.Stack{
		NamespaceID: "", CreatedAt: toolLockCheckAt(), UpdatedAt: toolLockCheckAt(), Tags: map[string]string{},
		Ref: ref, ID: stack.ID(ident.NewID("stk-")), Version: 0,
	}
	if err := s.CreateStack(t.Context(), st, ns.Fence()); err != nil {
		t.Fatalf("create stack: %v", err)
	}

	return ref
}
