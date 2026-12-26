package servertest_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/pkg/blob/fs"
	"opendustpan.org/opendustpan/pkg/dustpan"
)

// swapRetryTrips is the number of round trips that one failed attempt of the
// swap step adds to a restore: the 41 statements of the attempt, from the
// read of the staged schema to the rollback, and the 6 statements of the
// transaction that ends the claim of the step so that the runner runs it
// again (begin, minimum version, lock, clock, end, commit). The attempt
// counts the rows of each class of the dev strip once, so a new class adds
// one statement. The 47 statements of the first form count the eleven classes
// that were there before the Git host links; the two Git host classes add
// forgeStripClassTrips more. Each attempt takes the advisory lock of the
// server audit scope first, so it adds serverAuditLockTrips more. The check of
// the working break-glass accounts reads the clock and counts the live data
// before the swap fails, which adds breakGlassFloorRetryTrips. It also lists
// the namespaces that hold a break-glass account before the swap, which adds
// breakGlassScopeListRetryTrips. The dev strip counts the rows of the two
// tables of the agent records, one statement for each, which adds
// agentStripClassTrips.
// The swap decision reads the restore access setting at the start of each attempt, so
// each attempt adds swapAccessSettingReadTrips. The dev strip counts the TOTP
// factors, which adds totpStripClassTrips, and the step of the second factors
// runs before the swap fails, which adds mfaFactorStepTrips. Each attempt
// counts its try on the restore row and runs the first pass of the copy of the
// durable operations and steps before the lock fails, which adds
// swapTryCountTrips and swapFirstPassTrips. The dev strip counts the external
// principals, which adds externalStripClassTrips. The attempt makes no savepoint
// around the swap lock, which takes swapLockSavepointTrips off.
const swapRetryTrips = 47 + forgeStripClassTrips + serverAuditLockTrips +
	breakGlassFloorRetryTrips + breakGlassScopeListRetryTrips + agentStripClassTrips + swapAccessSettingReadTrips +
	totpStripClassTrips + mfaFactorStepTrips + swapHousekeepingTrips + swapTryCountTrips + swapFirstPassTrips +
	externalStripClassTrips - swapLockSavepointTrips

// swapAccessSettingReadTrips is the number of round trips of the reads of the
// restore access setting in the swap decision of one attempt: readAccessSetting
// and the static reader (pkg/backup/restore_access_setting.go:139 and :158)
// each make one read of a setting through pkg/setting/service.go, which is
// ListSettings (Effective) then GetSettingsState (Get), two statements. The
// step runs the decision before the first statement of ApplyRestoreArea, the
// read of swapStartSQL, so the decision of the next attempt falls in the
// round trips that withoutSwapRetries drops with the failed attempt. These
// reads are new in the count: before the reach setting, the test server
// wired no settings service, so both readers were nil and an attempt made no
// read of a setting. The reach setting needs a settings service, so
// serverOptions and explicitStoreOptions now wire one, and the readers of the
// restore access setting read through it in each attempt. These reads
// are not reads of the reach setting: the request cache is a value of the
// context, so each authorizer of one request shares the reach value.
const swapAccessSettingReadTrips = 2 * settingReadTrips

// agentStripClassTrips is the number of dev strip classes of the agent records
// (agent_record and agent_sponsor). The attempt of the swap counts the rows of
// each class once.
const agentStripClassTrips = 2

// externalStripClassTrips is the number of dev strip classes of the table
// external_principals. The attempt of the swap counts the rows of the class once.
const externalStripClassTrips = 1

// breakGlassFloorRetryTrips is the number of round trips of the check of the
// working break-glass accounts in a failed attempt of the swap step: the read
// of the clock and the count before the swap. The count after the swap does
// not run.
const breakGlassFloorRetryTrips = 2

// breakGlassScopeListRetryTrips is the number of round trips of the list of
// the namespaces that hold a break-glass account before the swap in a failed
// attempt of the swap step: ListBreakGlassNamespaceScopes. The data of this
// test holds no break-glass account in a namespace, so the list adds no count
// of a namespace. The list after the swap does not run.
const breakGlassScopeListRetryTrips = 1

// sqlstateDeadlock is the SQLSTATE of a transaction that PostgreSQL ended to
// break a deadlock.
const sqlstateDeadlock = "40P01"

// TestRoundTripsOfRestoreWithSwapConflict forces the lock conflict that
// sometimes ends the swap transaction of a restore on a machine under load,
// and counts the restore. A second connection holds a write lock on the
// durable operations table and asks for the installation row that the swap
// holds, so the two transactions wait for each other. The swap runs the
// deadlock check that finds the cycle, so PostgreSQL ends the swap. The
// runner runs the step again and the restore succeeds. The test checks the
// exact count of the restore with the failed attempt, and the exact count of
// the restore without it, which is the count that the other restore flows
// check. Both counts hold the reads of the claim before each write of the
// backup that the restore runs: the count without the failed swap is the
// count of restoreModel, which holds attemptClaimTrips (see
// roundtrips_test.go).
//
// A waiting backend runs its deadlock check once, deadlock_timeout after its
// wait starts, and PostgreSQL ends the backend that finds the cycle. The
// second connection sets a long deadlock_timeout, so it never checks. The
// hook of the tracer waits until the ask of the second connection waits for
// the installation row before the swap sends its lock, so the cycle is closed
// before the swap starts to wait, and the swap finds it at its check.
func TestRoundTripsOfRestoreWithSwapConflict(t *testing.T) {
	t.Parallel()

	size := backupSizes()[0]

	target, err := fs.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open backup target: %v", err)
	}

	h := newRoundTripHarness(t, traceBackup, dustpan.WithBackupTarget(target, "test"),
		dustpan.WithOperationLease(roundTripLease))
	h.seedUnits(size.units)

	run := h.runBackupAndRestoreWith(h.forceSwapConflict)

	schema := currentSchemaCounts(t, size.units)
	want := restoreModel().count(schema)

	checkCount(t, "restore of "+size.name+" without the failed swap", counted(run.restore), want)

	// The test forces one failed swap. On a loaded machine, a transaction of
	// the runner can end a later attempt in the same way, so the number of
	// attempts is not fixed. Each failed attempt costs swapRetryTrips, so the
	// expected count follows the number of attempts that the restore made.
	attempts := swapAttempts(withoutPrepares(run.restore))
	if attempts < 2 {
		t.Fatalf(
			"restore of %s made %d attempts of the swap, want at least 2: the forced conflict did not fail the swap",
			size.name,
			attempts,
		)
	}

	// The try after the first failed swap appends the audit entry of the first
	// rollback once.
	checkCount(t, fmt.Sprintf("restore of %s with %d failed swaps", size.name, attempts-1),
		withoutTimerReads(withoutPrepares(run.restore)), want+(attempts-1)*swapRetryTrips+swapRollbackEntryTrips)
}

// forceSwapConflict holds a write lock on the durable operations table, and
// closes a lock cycle with the first swap that locks the durable control
// tables. It returns the function that waits for the end of the conflict and
// fails the test when the swap was not the transaction that PostgreSQL ended.
func (h *rtHarness) forceSwapConflict() func() {
	h.t.Helper()

	ctx := h.t.Context()
	conn, tx, live := h.startConflictTx()

	watch, err := pgx.Connect(ctx, h.cluster.SchemaURL())
	if err != nil {
		h.t.Fatalf("connect the watcher: %v", err)
	}

	h.t.Cleanup(func() { closeTestConn(h.t, watch, "watcher") })

	done := make(chan error, 1)
	waited := make(chan error, 1)

	// The hook runs on the goroutine of the swap, before the swap sends its
	// lock on the durable control tables. The swap holds the installation row
	// at that point. The hook starts the ask of the installation row on the
	// conflicting connection and waits until that ask waits for the row. The
	// swap then sends its lock and waits for the conflicting transaction, so
	// the cycle is closed before the swap starts to wait, and the swap finds
	// it at its deadlock check deadlock_timeout later.
	h.tracer.setSwapHook(func() {
		go func() { done <- askForInstallationRow(ctx, tx, live) }()

		waited <- waitForConflictWait(ctx, watch, conn.PgConn().PID())
	})

	return func() {
		h.t.Helper()

		waitConflictResult(ctx, h.t, waited)
		waitConflictResult(ctx, h.t, done)
	}
}

// startConflictTx starts the conflicting transaction of forceSwapConflict:
// it connects, begins, sets the long deadlock_timeout, reads the live schema
// name, and takes the write lock on the durable operations table. It returns
// the connection, the transaction and the live schema name. The test ends
// the connection and the transaction.
func (h *rtHarness) startConflictTx() (*pgx.Conn, pgx.Tx, string) {
	h.t.Helper()

	ctx := h.t.Context()

	conn, err := pgx.Connect(ctx, h.cluster.SchemaURL())
	if err != nil {
		h.t.Fatalf("connect the conflicting transaction: %v", err)
	}

	h.t.Cleanup(func() { closeTestConn(h.t, conn, "conflicting") })

	tx, err := conn.Begin(ctx)
	if err != nil {
		h.t.Fatalf("begin the conflicting transaction: %v", err)
	}

	h.t.Cleanup(func() { rollbackConflictTx(h.t, tx) })

	// A waiting backend runs its deadlock check once, deadlock_timeout after
	// its wait starts, and PostgreSQL ends the backend that finds the cycle.
	// The long timeout keeps this transaction from checking, so the swap is
	// the only backend that checks and the swap is the one that PostgreSQL
	// ends. The statement needs a role that can set deadlock_timeout.
	if _, err = tx.Exec(ctx, "SET LOCAL deadlock_timeout = '1h'"); err != nil {
		h.t.Fatalf("set deadlock_timeout of the conflicting transaction: %v;"+
			" the test needs a role that can set deadlock_timeout", err)
	}

	// Read the live schema name before the conflict: the swap renames the
	// live schema aside, and the ask of the installation row must name the
	// control schema of the live installation.
	var live string
	if err = tx.QueryRow(ctx, "SELECT current_schema()").Scan(&live); err != nil {
		h.t.Fatalf("read the live schema: %v", err)
	}

	// The swap renames the live schema aside and then locks the durable
	// operations table in it. A write lock of this transaction makes the swap
	// wait.
	if _, err = tx.Exec(ctx, "LOCK TABLE durable_operations IN ROW EXCLUSIVE MODE"); err != nil {
		h.t.Fatalf("lock the durable operations table: %v", err)
	}

	return conn, tx, live
}

// waitConflictResult waits for the result of one part of the forced conflict,
// and fails the test when it is an error.
func waitConflictResult(ctx context.Context, t *testing.T, result <-chan error) {
	t.Helper()

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("force the swap conflict: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("wait for the forced swap conflict: %v", ctx.Err())
	}
}

// conflictWaiting finds the conflicting transaction when it waits for a
// lock.
const conflictWaiting = "SELECT count(*) FROM pg_stat_activity WHERE pid = $1 AND wait_event_type = 'Lock'"

// waitForConflictWait waits until the conflicting transaction waits for a
// lock. The conflicting transaction asks for the installation row, which the
// swap holds, so the wait closes the cycle when the swap starts to wait for
// the lock of the conflicting transaction.
func waitForConflictWait(ctx context.Context, watch *pgx.Conn, pid uint32) error {
	for {
		var waiting int
		if err := watch.QueryRow(ctx, conflictWaiting, pid).Scan(&waiting); err != nil {
			return fmt.Errorf("look for the waiting conflicting transaction: %w", err)
		}

		if waiting > 0 {
			return nil
		}

		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait for the conflicting transaction: %w", err)
		}
	}
}

// closeTestConn closes conn at the end of the test. The name names the
// connection in the log.
func closeTestConn(t *testing.T, conn *pgx.Conn, name string) {
	t.Helper()

	if err := conn.Close(context.WithoutCancel(t.Context())); err != nil {
		t.Logf("close the %s connection: %v", name, err)
	}
}

// rollbackConflictTx ends tx at the end of the test. A transaction that the
// test ended already is closed, which is not an error.
func rollbackConflictTx(t *testing.T, tx pgx.Tx) {
	t.Helper()

	if err := tx.Rollback(context.WithoutCancel(t.Context())); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		t.Logf("roll back the conflicting transaction: %v", err)
	}
}

// askForInstallationRow locks the installation row of live in tx and ends
// tx. The lock waits for the swap, and the swap waits for tx.
func askForInstallationRow(ctx context.Context, tx pgx.Tx, live string) error {
	_, err := tx.Exec(ctx, "SELECT state FROM "+pgx.Identifier{live + "_control"}.Sanitize()+
		".installation WHERE id = 1 FOR UPDATE")

	if rollbackErr := tx.Rollback(context.WithoutCancel(ctx)); rollbackErr != nil && err == nil {
		err = rollbackErr
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == sqlstateDeadlock {
		return fmt.Errorf("PostgreSQL ended the conflicting transaction and not the swap: %w", err)
	}

	return err
}

// TestSwapAttempts proves that swapAttempts counts each start of the swap
// step, so that the restore count follows the number of failed attempts and
// not a fixed number: a restore with three attempts has two failed swaps.
func TestSwapAttempts(t *testing.T) {
	t.Parallel()

	start := roundTrip{kind: "query", sql: swapStartSQL + " AND true", frame: ""}
	other := roundTrip{kind: "query", sql: "SELECT 1", frame: ""}
	prepare := roundTrip{kind: "prepare", sql: swapStartSQL, frame: ""}

	tests := []struct {
		name  string
		trips []roundTrip
		want  int
	}{
		{name: "no trips", trips: nil, want: 0},
		{name: "one attempt", trips: []roundTrip{other, start, other}, want: 1},
		{name: "one failed swap", trips: []roundTrip{start, other, start, other}, want: 2},
		{name: "two failed swaps", trips: []roundTrip{start, other, start, other, start}, want: 3},
		{name: "a prepare is not an attempt", trips: withoutPrepares([]roundTrip{prepare, start}), want: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := swapAttempts(tc.trips); got != tc.want {
				t.Fatalf("swapAttempts = %d, want %d", got, tc.want)
			}
		})
	}
}
