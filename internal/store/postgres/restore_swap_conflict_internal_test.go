package postgres

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/pkg/backup"
	"opendustpan.org/opendustpan/pkg/store/storetest"
)

// sqlstateDeadlock is the SQLSTATE of a transaction that PostgreSQL ended to
// break a deadlock.
const sqlstateDeadlock = "40P01"

// conflictWait bounds the wait of the forced conflict for the swap.
const conflictWait = 30 * time.Second

// swapDeadlockWait is the deadlock timeout of the connections of the swap.
// PostgreSQL checks for a cycle once, when the timer of a waiting transaction
// ends. The swap waits first, so its timer ends first. The check ends the
// swap only if the second transaction closed the cycle before that moment.
// If the second transaction is late by more than this time, the swap finds no
// cycle, never checks again, and the check of the second transaction ends the
// second transaction. The test holds only if the second transaction asks for
// its lock less than this time after the swap starts to wait. The test cannot
// wait for the second transaction first: the cycle exists only after the swap
// waits, and the timer of the swap starts when it waits. The delay is a poll
// of 5 ms and one statement, so the margin is much more than a loaded machine
// needs.
const swapDeadlockWait = 20 * time.Second

// otherDeadlockWait is the deadlock timeout of the second transaction. It is
// much longer than swapDeadlockWait, so the timer of the second transaction
// never ends before the timer of the swap, also if the second transaction
// closes the cycle late.
const otherDeadlockWait = 300 * time.Second

// errSwapNotWaiting reports that no swap waited for the lock of the second
// transaction in time.
var errSwapNotWaiting = errors.New("the swap did not wait for the lock in time")

// TestRestoreSwapLosesALockConflictOnTheDurableTables forces the conflict
// that can end a swap while another transaction writes the durable tables:
// the other transaction holds a write lock on the durable operations table
// and then asks for the installation row that the swap holds. The swap waits
// for the first lock in keepControlTables, so the two wait for each other.
// The swap is the one that waited first, so PostgreSQL ends the swap. The
// swap must roll back as a whole, with the error of the deadlock, and a
// second swap, as the retry of the step, must succeed.
func TestRestoreSwapLosesALockConflictOnTheDurableTables(t *testing.T) {
	t.Parallel()

	dbURL := membershipURL(t)
	s := openAt(t, withDeadlockTimeout(t, dbURL, swapDeadlockWait), "")
	staged := storetest.StageRestoreArea(t, s)

	tx := holdDurableOperations(t, dbURL)

	conflict := make(chan error, 1)

	go func() { conflict <- closeLockCycle(t.Context(), dbURL, tx) }()

	_, applyErr := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false))

	if err := <-conflict; err != nil {
		t.Fatalf("force the conflict: %v", err)
	}

	var pgErr *pgconn.PgError
	if !errors.As(applyErr, &pgErr) || pgErr.Code != sqlstateDeadlock {
		t.Fatalf("swap with a forced conflict = %v, want SQLSTATE %s", applyErr, sqlstateDeadlock)
	}

	ops := s.DurableOperationsPort()

	if _, ok := mustGetOperation(t.Context(), t, ops, staged.Swap.Operation).Step(backup.RestoreStepSwap); ok {
		t.Fatal("the failed swap recorded its step")
	}

	if _, err := s.ApplyRestoreArea(t.Context(), staged.Swap, staged.Area, backup.PlainSwap(false)); err != nil {
		t.Fatalf("swap after the conflict = %v, want nil", err)
	}

	if _, ok := mustGetOperation(t.Context(), t, ops, staged.Swap.Operation).Step(backup.RestoreStepSwap); !ok {
		t.Fatal("the swap after the conflict did not record its step")
	}
}

// withDeadlockTimeout returns dbURL with the deadlock timeout d for each
// connection that opens with it. The test user must be a superuser, as the
// test user of the PostgreSQL tests is.
func withDeadlockTimeout(t *testing.T, dbURL string, d time.Duration) string {
	t.Helper()

	u, err := url.Parse(dbURL)
	if err != nil {
		t.Fatalf("parse the database URL: %v", err)
	}

	q := u.Query()
	q.Set("deadlock_timeout", fmt.Sprintf("%dms", d.Milliseconds()))
	u.RawQuery = q.Encode()

	return u.String()
}

// holdDurableOperations starts a transaction on a second connection that
// holds a write lock on the durable operations table. The swap renames the
// live schema aside and then locks that table in it, so the lock makes the
// swap wait. The test ends the connection and the transaction.
func holdDurableOperations(t *testing.T, dbURL string) pgx.Tx {
	t.Helper()

	other, err := pgx.Connect(t.Context(), withDeadlockTimeout(t, dbURL, otherDeadlockWait))
	if err != nil {
		t.Fatalf("connect the second connection: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := other.Close(context.WithoutCancel(t.Context())); closeErr != nil {
			t.Logf("close the second connection: %v", closeErr)
		}
	})

	tx, err := other.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the second transaction: %v", err)
	}

	t.Cleanup(func() {
		// The conflict ends the transaction, so a closed transaction is not
		// an error.
		if rollbackErr := tx.Rollback(context.WithoutCancel(t.Context())); rollbackErr != nil &&
			!errors.Is(rollbackErr, pgx.ErrTxClosed) {
			t.Logf("roll back the second transaction: %v", rollbackErr)
		}
	})

	if _, err = tx.Exec(t.Context(), "LOCK TABLE durable_operations IN ROW EXCLUSIVE MODE"); err != nil {
		t.Fatalf("lock the durable operations table: %v", err)
	}

	return tx
}

// closeLockCycle waits until a swap waits for a lock of tx, then asks tx for
// the installation row that the swap holds, which closes a cycle. It ends tx
// after the answer. It returns an error when PostgreSQL ended tx and not the
// swap.
func closeLockCycle(ctx context.Context, dbURL string, tx pgx.Tx) (err error) {
	watch, connErr := pgx.Connect(ctx, dbURL)
	if connErr != nil {
		return fmt.Errorf("connect the watcher: %w", connErr)
	}

	defer func() {
		if closeErr := watch.Close(context.WithoutCancel(ctx)); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()

	const waiting = "SELECT count(*) FROM pg_stat_activity " +
		"WHERE wait_event_type = 'Lock' AND query LIKE 'LOCK TABLE %.durable_operations,%'"

	deadline := time.Now().Add(conflictWait)

	for time.Now().Before(deadline) {
		var n int
		if scanErr := watch.QueryRow(ctx, waiting).Scan(&n); scanErr != nil {
			return fmt.Errorf("look for the waiting swap: %w", scanErr)
		}

		if n > 0 {
			return askForInstallationRow(ctx, tx)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for the swap: %w", ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}

	return errSwapNotWaiting
}

// askForInstallationRow locks the installation row in tx and ends tx. The
// lock waits for the swap, and the swap waits for tx.
func askForInstallationRow(ctx context.Context, tx pgx.Tx) error {
	var live string
	if err := tx.QueryRow(ctx, "SELECT current_schema()").Scan(&live); err != nil {
		return fmt.Errorf("read the live schema: %w", err)
	}

	_, err := tx.Exec(ctx, "SELECT state FROM "+pgIdent(live+"_control")+".installation WHERE id = 1 FOR UPDATE")

	if rollbackErr := tx.Rollback(context.WithoutCancel(ctx)); rollbackErr != nil && err == nil {
		err = rollbackErr
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == sqlstateDeadlock {
		return fmt.Errorf("PostgreSQL ended the second transaction and not the swap: %w", err)
	}

	return err
}
