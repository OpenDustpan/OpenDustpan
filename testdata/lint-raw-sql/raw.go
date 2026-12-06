// Package rawsql is a fixture for the lint rule that refuses raw SQL in a
// store. `make lint-raw-sql-fixture` runs the linter on it and requires
// one report for each line that a trailing comment marks, and no other
// report. The repository lint skips it, because Go tools skip a testdata
// directory. The rules that read a call by the type of its receiver apply to
// this directory as they do to the store packages.
package rawsql

import (
	"context"
	"database/sql"
	"database/sql/driver"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OnSQL runs raw SQL on the handles of database/sql.
func OnSQL(ctx context.Context, db *sql.DB, tx *sql.Tx, conn *sql.Conn, stmt *sql.Stmt) error {
	if _, err := db.ExecContext(ctx, "SELECT 1"); err != nil { // finding
		return err
	}

	if _, err := tx.QueryContext(ctx, "SELECT 1"); err != nil { // finding
		return err
	}

	if _, err := stmt.ExecContext(ctx); err != nil { // finding
		return err
	}

	if _, err := db.PrepareContext(ctx, "SELECT 1"); err != nil { // finding
		return err
	}

	if err := conn.Raw(func(any) error { return nil }); err != nil { // finding
		return err
	}

	return conn.QueryRowContext(ctx, "SELECT 1").Scan(new(int)) // finding
}

// OnPgx runs raw SQL on the handles of pgx.
func OnPgx(ctx context.Context, tx pgx.Tx, pool *pgxpool.Pool, conn *pgx.Conn, ptx *pgxpool.Tx) error {
	if _, err := tx.Exec(ctx, "SELECT 1"); err != nil { // finding
		return err
	}

	if _, err := conn.Exec(ctx, "SELECT 1"); err != nil { // finding
		return err
	}

	if _, err := ptx.Exec(ctx, "SELECT 1"); err != nil { // finding
		return err
	}

	if _, err := tx.Prepare(ctx, "name", "SELECT 1"); err != nil { // finding
		return err
	}

	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"t"}, nil, nil); err != nil { // finding
		return err
	}

	var batch pgx.Batch

	batch.Queue("SELECT 1") // finding

	tx.SendBatch(ctx, &batch).Close() // finding

	return pool.QueryRow(ctx, "SELECT 1").Scan(new(int)) // finding
}

// OnPgConn runs raw SQL on the pgconn layer.
func OnPgConn(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.PgConn().ExecParams(ctx, "SELECT 1", nil, nil, nil, nil).Close(); err != nil { // finding
		return err
	}

	_, err := conn.PgConn().CopyFrom(ctx, nil, "COPY t FROM STDIN") // finding

	return err
}

// runner is a store-defined interface over a handle.
type runner interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	Query(ctx context.Context, query string, args ...any) error
}

// OnInterface runs raw SQL through the interface that a store defines. The
// variables have the names of types of the project that are called Query, to
// show that the name of a variable does not hide the call.
func OnInterface(ctx context.Context, r runner, view, principal runner) error {
	if _, err := r.ExecContext(ctx, "SELECT 1"); err != nil { // finding
		return err
	}

	if err := view.Query(ctx, "SELECT 1"); err != nil { // finding
		return err
	}

	return principal.Query(ctx, "SELECT 1") // finding
}

// embedded is a struct that embeds a transaction, so its calls have no sql type.
type embedded struct {
	*sql.Tx
}

// OnEmbedded runs raw SQL on the transaction that a struct embeds.
func OnEmbedded(ctx context.Context, e embedded) error {
	_, err := e.ExecContext(ctx, "SELECT 1") // finding

	return err
}

// forwardExec stands for a forwarder of statement.go that takes free text.
func forwardExec(string) {}

// OnForwarder calls a forwarder with text that nobody checked.
func OnForwarder(id string) {
	forwardExec("DELETE FROM grants WHERE id = " + id) // finding
}

// OnDriver runs raw SQL on the interfaces of database/sql/driver.
func OnDriver(ctx context.Context, c any, conn driver.Conn, prep driver.ConnPrepareContext, q driver.QueryerContext) error {
	if _, err := c.(driver.ExecerContext).ExecContext(ctx, "SELECT 1", nil); err != nil { // finding
		return err
	}

	if _, err := q.QueryContext(ctx, "SELECT 1", nil); err != nil { // finding
		return err
	}

	if _, err := conn.Prepare("SELECT 1"); err != nil { // finding
		return err
	}

	_, err := prep.PrepareContext(ctx, "SELECT 1") // finding

	return err
}
