// Package rawsql is a fixture for the lint rule that refuses raw SQL in a
// store. `make lint-raw-sql-fixture` runs the linter on it and requires
// one report for each line that a trailing comment marks, and no other
// report. The repository lint skips it, because Go tools skip a testdata
// directory. The rule that reads the name of a call applies to this directory
// as it does to the store packages.
package rawsql

import (
	"context"
	"database/sql"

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

	var batch pgx.Batch

	batch.Queue("SELECT 1") // finding

	tx.SendBatch(ctx, &batch).Close() // finding

	return pool.QueryRow(ctx, "SELECT 1").Scan(new(int)) // finding
}

// runner is a store-defined interface over a handle.
type runner interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// OnInterface runs raw SQL through the interface that a store defines.
func OnInterface(ctx context.Context, r runner) error {
	_, err := r.ExecContext(ctx, "SELECT 1") // finding

	return err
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
