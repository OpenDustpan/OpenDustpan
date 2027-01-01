package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/auditlock"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
)

// TestKeepControlTablesCopiesTheChangesOfTheFirstPass proves the second pass
// of the copy of the durable operations and steps. The first pass runs
// before the lock, so the live rows can change after it: a claim renews, an
// operation ends with its steps, a new operation and a new step land. The
// restored schema must end with the rows of the live schema at the lock, in
// all columns.
func TestKeepControlTablesCopiesTheChangesOfTheFirstPass(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := connectKeepControl(t)
	other := connectKeepControl(t)
	live := durableSchema(t, conn, "from-backup", 3)
	previous := durableSchema(t, conn, "live", 5)
	prev := pgx.Identifier{previous}.Sanitize()

	seed := []string{
		"INSERT INTO " + prev + ".durable_operations (id, start_key, kind, input, version, state, attempt," +
			" last_error, claim_owner, claim_token, claim_expires_at_ms, cancel_requested, not_before_ms," +
			" created_at_ms, updated_at_ms) VALUES ('op-gone', 'gone', 'kind-a', '', 0, 'succeeded', 1, ''," +
			" NULL, 1, NULL, false, 0, 0, 0), ('op-kept', 'kept', 'kind-a', '', 0, 'succeeded', 1, '', NULL, 1," +
			" NULL, false, 0, 0, 0)",
		"INSERT INTO " + prev + ".durable_steps (operation_id, name, seq, result, done_at_ms) VALUES" +
			" ('op-gone', 'one', 1, '', 0), ('op-kept', 'one', 1, '\\x01', 0)",
	}

	for _, stmt := range seed {
		if _, err := conn.Exec(ctx, stmt); err != nil {
			t.Fatalf("seed the live schema: %v", err)
		}
	}

	// The changes run on another connection after the first pass, while the
	// copy holds no lock on the live tables.
	changes := []string{
		"UPDATE " + prev + ".durable_operations SET claim_token = 6, claim_expires_at_ms = 1 WHERE id = 'op-live'",
		"DELETE FROM " + prev + ".durable_operations WHERE id = 'op-gone'",
		"INSERT INTO " + prev + ".durable_operations (id, start_key, kind, input, version, state, attempt," +
			" last_error, claim_owner, claim_token, claim_expires_at_ms, cancel_requested, not_before_ms," +
			" created_at_ms, updated_at_ms) VALUES ('op-new', 'new', 'kind-a', '\\x02', 0, 'pending', 0, ''," +
			" NULL, 0, NULL, false, 0, 0, 0)",
		"INSERT INTO " + prev + ".durable_steps (operation_id, name, seq, result, done_at_ms) VALUES" +
			" ('op-kept', 'two', 2, '\\x03', 7), ('op-new', 'one', 1, '', 0)",
		"UPDATE " + prev + ".durable_steps SET result = '\\x04' WHERE operation_id = 'op-live'",
	}

	s := new(Store)
	hooked := false
	s.swapBeforeLockHook = func(ctx context.Context) {
		hooked = true

		for _, stmt := range changes {
			if _, err := other.Exec(ctx, stmt); err != nil {
				t.Errorf("change the live schema after the first pass: %v", err)
			}
		}
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	srv := serverAuditTx{q: db.New(tx), open: auditlock.Open{}}
	if keepErr := s.keepControlTables(ctx, tx, srv, live, previous); keepErr != nil {
		if rollbackErr := tx.Rollback(ctx); rollbackErr != nil {
			t.Errorf("roll back: %v", rollbackErr)
		}

		t.Fatalf("keep control tables: %v", keepErr)
	}

	if commitErr := tx.Commit(ctx); commitErr != nil {
		t.Fatalf("commit: %v", commitErr)
	}

	if !hooked {
		t.Fatal("the copy did not run the hook between the two passes")
	}

	for _, table := range []string{"durable_operations", "durable_steps"} {
		checkSameRows(t, conn, table, live, previous)
	}
}

// checkSameRows fails the test when table holds other rows in the schema a
// than in the schema b.
func checkSameRows(t *testing.T, conn *pgx.Conn, table, a, b string) {
	t.Helper()

	ta := pgx.Identifier{a, table}.Sanitize()
	tb := pgx.Identifier{b, table}.Sanitize()

	var diff, rows int

	query := "SELECT (SELECT count(*) FROM ((TABLE " + ta + " EXCEPT TABLE " + tb + ") UNION ALL (TABLE " + tb +
		" EXCEPT TABLE " + ta + ")) d), (SELECT count(*) FROM " + tb + ")"
	if err := conn.QueryRow(t.Context(), query).Scan(&diff, &rows); err != nil {
		t.Fatalf("compare %s: %v", table, err)
	}

	if diff != 0 || rows == 0 {
		t.Fatalf("%s: %d rows differ between the restored and the live schema (%d live rows), want 0",
			table, diff, rows)
	}
}

// TestDurableBulkCopySkipsTheStepsOfALaterOperation proves that the first pass
// of the copy keeps the foreign key of the steps. The pass takes no lock, and
// each statement reads the committed rows at its start: an operation and its
// step can land after the copy of the operations and before the copy of the
// steps. The first pass must skip that step, so that it does not fail and roll
// back the swap, and the second pass must copy it.
func TestDurableBulkCopySkipsTheStepsOfALaterOperation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn := connectKeepControl(t)
	other := connectKeepControl(t)
	live := durableSchema(t, conn, "from-backup", 3)
	previous := durableSchema(t, conn, "live", 5)
	prev := pgx.Identifier{previous}.Sanitize()

	later := []string{
		"INSERT INTO " + prev + ".durable_operations (id, start_key, kind, input, version, state, attempt," +
			" last_error, claim_owner, claim_token, claim_expires_at_ms, cancel_requested, not_before_ms," +
			" created_at_ms, updated_at_ms) VALUES ('op-later', 'later', 'kind-a', '', 0, 'running', 1, ''," +
			" 'instance-b', 1, 9, false, 0, 0, 0)",
		"INSERT INTO " + prev + ".durable_steps (operation_id, name, seq, result, done_at_ms) VALUES" +
			" ('op-later', 'one', 1, '\\x05', 0)",
	}

	kept, err := keptControlTables()
	if err != nil {
		t.Fatalf("kept control tables: %v", err)
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}

	defer func() {
		if rollbackErr := tx.Rollback(context.WithoutCancel(ctx)); rollbackErr != nil &&
			!errors.Is(rollbackErr, pgx.ErrTxClosed) {
			t.Errorf("roll back: %v", rollbackErr)
		}
	}()

	firstPassWithLaterWrites(t, tx, durableBulkCopy(live, previous, kept), laterWrites{
		conn: other, after: "INSERT INTO " + pgx.Identifier{live}.Sanitize() + ".durable_operations ", stmts: later,
	})

	if err = execControlCopy(ctx, tx, lockedControlCopy(live, previous, kept)); err != nil {
		t.Fatalf("second pass: %v", err)
	}

	if err = tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	for _, table := range []string{"durable_operations", "durable_steps"} {
		checkSameRows(t, conn, table, live, previous)
	}
}

// laterWrites are the statements stmts that the connection conn runs right
// after the statement of the first pass that starts with after.
type laterWrites struct {
	conn  *pgx.Conn
	after string
	stmts []string
}

// firstPassWithLaterWrites runs the statements of the first pass in tx, and
// runs the statements of later on its connection right after the statement
// that starts with later.after: the writes commit between two statements of
// the pass.
func firstPassWithLaterWrites(t *testing.T, tx pgx.Tx, stmts []string, later laterWrites) {
	t.Helper()

	ctx := t.Context()

	for _, stmt := range stmts {
		if err := execControlCopy(ctx, tx, []string{stmt}); err != nil {
			t.Fatalf("first pass: %v", err)
		}

		if !strings.HasPrefix(stmt, later.after) {
			continue
		}

		for _, change := range later.stmts {
			if _, err := later.conn.Exec(ctx, change); err != nil {
				t.Fatalf("write the live schema between two statements of the first pass: %v", err)
			}
		}
	}
}
