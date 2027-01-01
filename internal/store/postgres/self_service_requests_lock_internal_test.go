package postgres

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/selfservice/selfservicetest/requesttest"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/selfservicestore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

func selfServiceLockEntry(ns namespace.Name) audit.Entry {
	e := coEntry("test:append")[0]
	e.Namespace = ns

	return e
}

// TestSelfServiceSubmitsNextToOtherAppends submits requests while other writes append
// to the same namespace. Each write succeeds and has its entry: no two appends take
// one sequence.
func TestSelfServiceSubmitsNextToOtherAppends(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	h := selfServiceGuardHarness(t, s)
	store := h.Requests(nil)

	before := AuditCountForTest(t, s, requesttest.Ours)
	writes := make([]func(ctx context.Context) error, 0, 2*raceWriters)

	for i := range raceWriters {
		create := requesttest.NewCreate(fmt.Sprintf("race-%d", i))

		writes = append(writes,
			func(ctx context.Context) error {
				_, _, err := store.Submit(ctx, create, h.Fence)

				return err
			},
			func(ctx context.Context) error {
				return s.inSharedAppendTx(ctx, h.Fence, func(tx auditlock.Tx) error {
					_, err := appendAuditEntry(ctx, tx, selfServiceLockEntry(requesttest.Ours))

					return err
				})
			},
		)
	}

	if err := runAtOnce(t, writes); err != nil {
		t.Fatalf("writes at the same time: %v", err)
	}

	if got := AuditCountForTest(t, s, requesttest.Ours) - before; got != len(writes) {
		t.Fatalf("audit entries = %d more, want one for each of %d writes", got, len(writes))
	}
}

// TestSelfServiceReadAppendsNothing proves that the transaction of a read holds no
// audit lock, and that an append with it is refused.
func TestSelfServiceReadAppendsNothing(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	ensureInternalNamespace(t, s, requesttest.Ours)

	err := selfServiceRunner{s: s, units: nil}.Read(t.Context(), func(tx selfservicestore.RequestTx) error {
		return tx.Append(t.Context(), []audit.Entry{selfServiceLockEntry(requesttest.Ours)})
	})
	if !errors.Is(err, auditlock.ErrNotLocked) {
		t.Fatalf("append in a read = %v, want auditlock.ErrNotLocked", err)
	}
}

// checkNamespaceIsLocked checks that another transaction holds the row of ns alone.
func checkNamespaceIsLocked(t *testing.T, s *Store, ns namespace.Name) {
	t.Helper()

	// The row of a locked namespace is not in the answer.
	const ask = `SELECT count(*) FROM (SELECT 1 FROM namespaces WHERE name = $1 FOR SHARE SKIP LOCKED) AS n`

	var free int
	if err := s.pool.QueryRow(t.Context(), ask, ns.String()).Scan(&free); err != nil {
		t.Fatalf("look for the lock of %s: %v", ns, err)
	}

	if free != 0 {
		t.Errorf("no transaction holds the namespace %s alone", ns)
	}
}

// swapOpenForTest is the Open of a swap: its transaction holds the lock of @server.
func swapOpenForTest(q *db.Queries) auditlock.Open { return auditlock.NewOpen(q).WithServerLock() }

func restoredForTest(q *db.Queries, locks map[namespace.Name]auditlock.Tx) restoredSelfServiceTx {
	return restoredSelfServiceTx{selfServiceTx: &selfServiceTx{
		tx: nil, q: q, units: nil, locked: auditlock.Tx{},
		fence: namespace.Fence{Namespace: "", FailoverVersion: 0}, starts: nil,
	}, locks: locks, inFlight: nil}
}

// TestRestoredLockStartsNoLimit locks two namespaces as a swap does. The transaction
// keeps no time limit and takes no place in the write queue, so a long swap can end.
func TestRestoredLockStartsNoLimit(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	both := []namespace.Name{requesttest.Ours, requesttest.Theirs}

	for _, ns := range both {
		ensureInternalNamespace(t, s, ns)
	}

	const sql = `SELECT current_setting('transaction_timeout'),
    (SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND pid = pg_backend_pid())`

	err := s.runTxHandle(t.Context(), func(tx pgx.Tx, q *db.Queries) error {
		var (
			before, after string
			locks         int
		)

		if err := tx.QueryRow(t.Context(), sql).Scan(&before, &locks); err != nil {
			return fmt.Errorf("read the limit before the locks: %w", err)
		}

		if _, err := lockNamespacesInOrder(t.Context(), swapOpenForTest(q), both); err != nil {
			return err
		}

		if err := tx.QueryRow(t.Context(), sql).Scan(&after, &locks); err != nil {
			return fmt.Errorf("read the limit after the locks: %w", err)
		}

		if after != before || locks != 0 {
			t.Errorf("limit %s and %d advisory locks after the locks of a swap, want %s and none", after, locks, before)
		}

		return nil
	}, nil)
	if err != nil {
		t.Fatalf("lock two namespaces: %v", err)
	}
}

// TestRestoredLockNeedsTheServerLock asks for the lock of a swap in transactions that do
// not hold the lock of @server. Such a write must wait in the queue.
func TestRestoredLockNeedsTheServerLock(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	ensureInternalNamespace(t, s, requesttest.Ours)

	err := s.runTxHandle(t.Context(), func(_ pgx.Tx, q *db.Queries) error {
		for name, open := range map[string]auditlock.Open{
			"no lock of the scope @server": auditlock.NewOpen(q),
			"the zero value":               {},
		} {
			_, err := auditlock.Restored(t.Context(), open, requesttest.Ours)
			if !errors.Is(err, auditlock.ErrNotOpen) {
				t.Errorf("%s: lock of a swap = %v, want auditlock.ErrNotOpen", name, err)
			}
		}

		return nil
	}, nil)
	if err != nil {
		t.Fatalf("transaction: %v", err)
	}
}

// TestRestoredSelfServiceAppends appends to two namespaces in one transaction, as a
// swap does. Both stay locked until the commit.
func TestRestoredSelfServiceAppends(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	both := []namespace.Name{requesttest.Ours, requesttest.Theirs}

	for _, ns := range both {
		ensureInternalNamespace(t, s, ns)
	}

	err := s.runTxHandle(t.Context(), func(_ pgx.Tx, q *db.Queries) error {
		locks, err := lockNamespacesInOrder(t.Context(), swapOpenForTest(q), both)
		if err != nil {
			return err
		}

		err = restoredForTest(q, locks).Append(t.Context(), []audit.Entry{
			selfServiceLockEntry(both[0]), selfServiceLockEntry(both[1]),
		})
		if err != nil {
			return err
		}

		for _, ns := range both {
			checkNamespaceIsLocked(t, s, ns)
		}

		return nil
	}, nil)
	if err != nil {
		t.Fatalf("append to two namespaces: %v", err)
	}

	for _, ns := range both {
		if got := AuditCountForTest(t, s, ns); got != 1 {
			t.Errorf("audit entries of %s = %d, want 1", ns, got)
		}
	}
}

// TestRestoredSelfServiceAppendRefusals sends an entry of a namespace that has no lock,
// and asks for the lock of a scope that is no namespace.
func TestRestoredSelfServiceAppendRefusals(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	ensureInternalNamespace(t, s, requesttest.Ours)
	ensureInternalNamespace(t, s, requesttest.Theirs)

	err := s.runTxHandle(t.Context(), func(_ pgx.Tx, q *db.Queries) error {
		locks, err := lockNamespacesInOrder(t.Context(), swapOpenForTest(q), []namespace.Name{requesttest.Ours})
		if err != nil {
			return err
		}

		return restoredForTest(q, locks).Append(
			t.Context(), []audit.Entry{selfServiceLockEntry(requesttest.Theirs)},
		)
	}, nil)
	if !errors.Is(err, auditlock.ErrNotLocked) {
		t.Errorf("append with the lock of another namespace = %v, want auditlock.ErrNotLocked", err)
	}

	for _, ns := range []namespace.Name{"ghost", audit.ServerScope} {
		err := s.runTxHandle(t.Context(), func(_ pgx.Tx, q *db.Queries) error {
			_, err := lockNamespacesInOrder(t.Context(), swapOpenForTest(q), []namespace.Name{ns})

			return err
		}, nil)
		if !errors.Is(err, namespace.ErrNotFound) {
			t.Errorf("lock of %s = %v, want namespace.ErrNotFound", ns, err)
		}
	}
}

// TestNamespaceLocksHaveOneOrder asks for the locks of two namespaces in both orders,
// while another transaction holds the first one by name. Each time, the waiting
// transaction does not hold the second one yet. So two such transactions cannot
// deadlock.
func TestNamespaceLocksHaveOneOrder(t *testing.T) {
	t.Parallel()

	for name, order := range map[string][]namespace.Name{
		"by name":             {requesttest.Theirs, requesttest.Ours},
		"the other way round": {requesttest.Ours, requesttest.Theirs},
		"with one name twice": {requesttest.Ours, requesttest.Theirs, requesttest.Ours},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkLockOrder(t, order)
		})
	}
}

// checkLockOrder locks the namespaces of order while another transaction holds Theirs,
// which is the first one by name.
func checkLockOrder(t *testing.T, order []namespace.Name) {
	t.Helper()

	s := openForSavedViews(t)
	ensureInternalNamespace(t, s, requesttest.Ours)
	held := ensureInternalNamespace(t, s, requesttest.Theirs)

	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() { rollbackTestTx(t, tx) })

	if _, err = auditlock.Fence(t.Context(), auditlock.NewOpen(db.New(tx)), held); err != nil {
		t.Fatalf("lock the first namespace: %v", err)
	}

	done := make(chan error, 1)

	go func() {
		done <- s.runTxHandle(t.Context(), func(_ pgx.Tx, q *db.Queries) error {
			_, lockErr := lockNamespacesInOrder(t.Context(), swapOpenForTest(q), order)

			return lockErr
		}, nil)
	}()

	waitForBlockedWrite(t, s, done)

	const second = "SELECT 1 FROM namespaces WHERE name = $1 FOR UPDATE NOWAIT"
	if _, err = tx.Exec(t.Context(), second, requesttest.Ours.String()); err != nil {
		t.Fatalf("lock the second namespace next to the waiting transaction = %v, want the lock", err)
	}

	if err = tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if err = <-done; err != nil {
		t.Fatalf("lock the namespaces after the commit = %v, want nil", err)
	}
}

// TestSelfServiceSubmitTakesTheNamespaceAlone holds the namespace as a write that
// appends nothing does. A submit counts requests, revisions and quota, so it must run
// next to no other write of the namespace: it waits until that write ends. Each case
// holds only one of the two locks, so a submit that takes one of them only fails.
func TestSelfServiceSubmitTakesTheNamespaceAlone(t *testing.T) {
	t.Parallel()

	for name, hold := range map[string]string{
		"the row":         "SELECT 1 FROM namespaces WHERE name = $1 FOR SHARE",
		"the write queue": auditlock.SharedQueueSQL,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			checkSubmitWaitsFor(t, hold)
		})
	}
}

// checkSubmitWaitsFor submits a request while another transaction holds what the
// statement hold takes.
func checkSubmitWaitsFor(t *testing.T, hold string) {
	t.Helper()

	s := openForSavedViews(t)
	h := selfServiceGuardHarness(t, s)
	store := h.Requests(nil)

	tx, err := s.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	t.Cleanup(func() { rollbackTestTx(t, tx) })

	if _, err = tx.Exec(t.Context(), hold, requesttest.Ours.String()); err != nil {
		t.Fatalf("share the namespace: %v", err)
	}

	done := make(chan error, 1)

	go func() {
		_, _, submitErr := store.Submit(t.Context(), requesttest.NewCreate("alone"), h.Fence)
		done <- submitErr
	}()

	waitForBlockedWrite(t, s, done)

	if err = tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if err = <-done; err != nil {
		t.Fatalf("Submit() after the other write = %v, want nil", err)
	}
}

// TestSelfServiceMarkerNeedsTheAuditLock makes a marker with a transaction that does
// not hold the lock of the namespace of the fence.
func TestSelfServiceMarkerNeedsTheAuditLock(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	fence := ensureInternalNamespace(t, s, requesttest.Ours)
	ensureInternalNamespace(t, s, requesttest.Theirs)

	for name, locked := range map[string]auditlock.Tx{
		"no lock":                       {},
		"the lock of another namespace": lockedForTest(t, s, requesttest.Theirs),
	} {
		if _, err := selfServiceMarker(locked, fence); !errors.Is(err, auditlock.ErrNotLocked) {
			t.Errorf("selfServiceMarker with %s = %v, want auditlock.ErrNotLocked", name, err)
		}
	}
}

// TestEndRestoredSelfServiceInTwoNamespaces ends a revision in flight in each of two
// namespaces in one transaction. Each namespace gets its audit entry.
func TestEndRestoredSelfServiceInTwoNamespaces(t *testing.T) {
	t.Parallel()

	s := openForSavedViews(t)
	h := selfServiceGuardHarness(t, s)
	before := map[namespace.Name]int{}

	for _, fence := range []namespace.Fence{h.Fence, h.TheirFence} {
		create := requesttest.NewCreate("restored")
		create.Request.Ref.Namespace = fence.Namespace
		create.Revision.Document.Namespace = fence.Namespace

		for i := range create.Audit {
			create.Audit[i].Namespace = fence.Namespace
		}

		if _, _, err := h.Requests(nil).Submit(t.Context(), create, fence); err != nil {
			t.Fatalf("Submit() in %s = %v, want nil", fence.Namespace, err)
		}

		before[fence.Namespace] = AuditCountForTest(t, s, fence.Namespace)
	}

	err := s.runTxHandle(t.Context(), func(_ pgx.Tx, q *db.Queries) error {
		return endRestoredSelfService(t.Context(), swapOpenForTest(q), "rst-1")
	}, nil)
	if err != nil {
		t.Fatalf("end the restored revisions: %v", err)
	}

	for ns, n := range before {
		if got := AuditCountForTest(t, s, ns) - n; got != 1 {
			t.Errorf("audit entries of %s = %d more, want 1", ns, got)
		}
	}
}
