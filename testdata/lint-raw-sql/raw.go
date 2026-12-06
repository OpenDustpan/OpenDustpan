// Package rawsql is a fixture for the lint rule that refuses raw SQL on a
// database handle. `make lint-raw-sql-fixture` runs the linter on it and
// requires one finding for each call below. The repository lint skips it,
// because Go tools skip a testdata directory.
package rawsql

import (
	"context"
	"database/sql"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OnSQL runs raw SQL on the three handles of database/sql.
func OnSQL(ctx context.Context, db *sql.DB, tx *sql.Tx, conn *sql.Conn) error {
	if _, err := db.ExecContext(ctx, "SELECT 1"); err != nil {
		return err
	}

	if _, err := tx.QueryContext(ctx, "SELECT 1"); err != nil {
		return err
	}

	return conn.QueryRowContext(ctx, "SELECT 1").Scan(new(int))
}

// OnPgx runs raw SQL on a transaction and on a pool of pgx.
func OnPgx(ctx context.Context, tx pgx.Tx, pool *pgxpool.Pool) error {
	if _, err := tx.Exec(ctx, "SELECT 1"); err != nil {
		return err
	}

	return pool.QueryRow(ctx, "SELECT 1").Scan(new(int))
}
