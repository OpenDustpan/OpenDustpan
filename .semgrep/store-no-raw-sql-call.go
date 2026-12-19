// Test cases of the semgrep rules store-no-raw-sql-call and
// store-no-anonymous-sql-type. Run them with semgrep --test (make semgrep).
// The Go tool skips this directory, because its name starts with a dot.

package fixture

import (
	"context"
	"database/sql"
	"net/url"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ruleid: store-no-anonymous-sql-type
func onAnonymousInterface(ctx context.Context, anon interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}) error {
	// ruleid: store-no-raw-sql-call
	_, err := anon.Exec(ctx, "DELETE FROM stacks")
	return err
}

func onAnonymousStruct(ctx context.Context, tx pgx.Tx) error {
	// ruleid: store-no-anonymous-sql-type
	holder := struct{ pgx.Tx }{tx}
	// ruleid: store-no-raw-sql-call
	_, err := holder.Exec(ctx, "DELETE FROM stacks")
	return err
}

// ruleid: store-no-anonymous-sql-type
func onTypeParameter[T interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}](ctx context.Context, x T) error {
	// ruleid: store-no-raw-sql-call
	_, err := x.Exec(ctx, "DELETE FROM stacks")
	return err
}

func onNamedHandle(ctx context.Context, tx pgx.Tx, db *sql.DB) error {
	// ruleid: store-no-raw-sql-call
	_, err := tx.Exec(ctx, "DELETE FROM stacks")
	if err != nil {
		return err
	}
	// ruleid: store-no-raw-sql-call
	rows, err := tx.Query(ctx, "SELECT 1")
	if err != nil {
		return err
	}
	rows.Close()
	// ruleid: store-no-raw-sql-call
	_ = tx.QueryRow(ctx, "SELECT 1")
	// ruleid: store-no-raw-sql-call
	_, err = db.ExecContext(ctx, "DELETE FROM stacks")
	return err
}

// execRunner is a named interface. A call on a named type is the allowed
// form: the forbidigo rule reads it, and the statement type uses it.
type execRunner interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type statement struct{ text string }

func statementOf(text string) statement { return statement{text: text} }

func (s statement) exec(_ context.Context, _ execRunner, _ ...any) error { return nil }

func onStatementPath(ctx context.Context, x execRunner) error {
	// ok: store-no-raw-sql-call
	return statementOf("DELETE FROM stacks").exec(ctx, x)
}

func notSQL(u *url.URL, results pgx.BatchResults) error {
	// ok: store-no-raw-sql-call
	_ = u.Query()
	// ok: store-no-raw-sql-call
	_, err := results.Exec()
	return err
}
