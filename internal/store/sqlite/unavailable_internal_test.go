package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	sqlite3 "github.com/ncruces/go-sqlite3"

	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// openShortBusy opens path through the guarded driver with a 1 ms busy bound.
func openShortBusy(t *testing.T, path string) *sql.DB {
	t.Helper()

	conn, err := openGuarded(fmt.Sprintf("file:%s?_pragma=busy_timeout(1)&_txlock=immediate", path))
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	t.Cleanup(func() {
		if closeErr := conn.Close(); closeErr != nil {
			t.Logf("close: %v", closeErr)
		}
	})

	return conn
}

// busyCase is one statement and what translate must make of its error.
type busyCase struct {
	name        string
	run         func() error
	unavailable bool
}

// busyCases returns the table of TestTranslate: statements on waiter while
// hold keeps the write lock.
func busyCases(t *testing.T, waiter *sql.DB, hold *sql.Tx) []busyCase {
	t.Helper()

	wrap := func(what string, err error) error {
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}

		return nil
	}

	return []busyCase{
		{"begin while another writer holds the lock", func() error {
			tx, err := waiter.BeginTx(t.Context(), nil)
			if err == nil {
				err = tx.Rollback()
			}

			return wrap("begin", err)
		}, true},
		{"exec while another writer holds the lock", func() error {
			_, err := waiter.ExecContext(t.Context(), `INSERT INTO t (id) VALUES (1)`)

			return wrap("insert", err)
		}, true},
		{"constraint error passes through", func() error {
			_, err := hold.ExecContext(t.Context(), `INSERT INTO t (id) VALUES (2)`)
			if err != nil {
				return wrap("first insert", err)
			}

			_, err = hold.ExecContext(t.Context(), `INSERT INTO t (id) VALUES (2)`)

			return wrap("second insert", err)
		}, false},
		{"syntax error passes through", func() error {
			_, err := hold.ExecContext(t.Context(), `NOT SQL`)

			return wrap("syntax", err)
		}, false},
	}
}

func TestTranslate(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "busy.db")
	holder := openShortBusy(t, path)
	waiter := openShortBusy(t, path)

	if _, err := holder.ExecContext(t.Context(), `CREATE TABLE t (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("create table: %v", err)
	}

	hold, err := holder.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatalf("hold the write lock: %v", err)
	}

	t.Cleanup(func() {
		if rollbackErr := hold.Rollback(); rollbackErr != nil {
			t.Logf("rollback: %v", rollbackErr)
		}
	})

	for _, tc := range busyCases(t, waiter, hold) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkBusy(t, tc)
		})
	}
}

// checkBusy checks the error of one statement.
func checkBusy(t *testing.T, tc busyCase) {
	t.Helper()

	err := tc.run()
	if err == nil {
		t.Fatal("got no error")
	}

	// The driver reports a busy error as a result code, and an error of any
	// other class as *sqlite3.Error or as a result code: both are driver errors.
	if _, ok := errors.AsType[sqlite3.ErrorCode](err); !ok {
		t.Fatalf("err = %v lost the driver error", err)
	}

	got, translated := errors.AsType[*storeerr.Error](err)
	translated = translated && got != nil

	if !tc.unavailable {
		if translated || errors.Is(err, namespace.ErrUnavailable) {
			t.Fatalf("err = %v, want a pass-through", err)
		}

		return
	}

	if !translated || !errors.Is(err, namespace.ErrUnavailable) || got.Class() != storeerr.Busy {
		t.Fatalf("err = %v, want ErrUnavailable of class busy", err)
	}
}

// endlessCount is a query that does not end by itself.
const endlessCount = `WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT count(*) FROM c`

// TestAnInterruptGivesTheErrorOfTheContext ends the context of a statement while
// the statement runs. Each way to run it gives the error of the context, and no
// error of the driver.
// Real time: it proves that a real context ends a statement that runs.
func TestAnInterruptGivesTheErrorOfTheContext(t *testing.T) {
	t.Parallel()

	calls := map[string]func(ctx context.Context, conn *sql.DB) error{
		"exec": func(ctx context.Context, conn *sql.DB) error {
			_, err := conn.ExecContext(ctx, `CREATE TABLE endless AS `+endlessCount)

			return wrapStep("run the statement", err)
		},
		"exec of a prepared statement": func(ctx context.Context, conn *sql.DB) error {
			if _, err := conn.ExecContext(ctx, `CREATE TABLE counts (n INTEGER)`); err != nil {
				return wrapStep("create the table", err)
			}

			// An argument makes database/sql prepare the statement, as each write
			// of the store does.
			_, err := conn.ExecContext(ctx,
				`INSERT INTO counts WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c)
SELECT count(*) + ? FROM c`, 1)

			return wrapStep("run the statement", err)
		},
		"query": func(ctx context.Context, conn *sql.DB) error {
			var n int64

			return wrapStep("query", conn.QueryRowContext(ctx, endlessCount).Scan(&n))
		},
		"exec in a transaction": func(ctx context.Context, conn *sql.DB) error {
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				return wrapStep("begin", err)
			}

			_, err = tx.ExecContext(ctx, `CREATE TABLE endless AS `+endlessCount)

			// database/sql rolls back when the context ends, so this rollback can
			// find an ended transaction.
			if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
				t.Logf("rollback: %v", rollbackErr)
			}

			return wrapStep("run the statement", err)
		},
	}

	for name, call := range calls {
		t.Run(name+" at a deadline", func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()

			checkInterrupted(
				t,
				call(ctx, openShortBusy(t, filepath.Join(t.TempDir(), "a.db"))),
				context.DeadlineExceeded,
			)
		})

		t.Run(name+" at a cancel", func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			conn := openShortBusy(t, filepath.Join(t.TempDir(), "a.db"))
			stop := time.AfterFunc(200*time.Millisecond, cancel)
			defer stop.Stop()

			checkInterrupted(t, call(ctx, conn), context.Canceled)
		})
	}
}

// TestAnEndedContextOfTheConnection calls the driver connection with a context
// that has already ended. database/sql stops such a call, so the test goes
// around it. A begin and a prepare give the error of the context.
func TestAnEndedContextOfTheConnection(t *testing.T) {
	t.Parallel()

	ended, cancel := context.WithCancel(t.Context())
	cancel()

	for name, call := range map[string]func(c *guardedConn) error{
		"begin": func(c *guardedConn) error {
			_, err := c.BeginTx(ended, driver.TxOptions{Isolation: 0, ReadOnly: false})

			return err
		},
		"prepare": func(c *guardedConn) error {
			_, err := c.PrepareContext(ended, `SELECT 1`)

			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			conn, err := openShortBusy(t, filepath.Join(t.TempDir(), "a.db")).Conn(t.Context())
			if err != nil {
				t.Fatalf("take a connection: %v", err)
			}

			defer func() {
				if closeErr := conn.Close(); closeErr != nil {
					t.Logf("close: %v", closeErr)
				}
			}()

			err = conn.Raw(func(raw any) error {
				c, ok := raw.(*guardedConn)
				if !ok {
					return errDriverShape
				}

				return call(c)
			})

			checkInterrupted(t, err, context.Canceled)
		})
	}
}

// wrapStep names the step of err, and returns nil for no error.
func wrapStep(step string, err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("%s: %w", step, err)
}

// checkInterrupted checks that err is want and holds no error of the driver.
func checkInterrupted(t *testing.T, err, want error) {
	t.Helper()

	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}

	if _, ok := errors.AsType[sqlite3.ErrorCode](err); ok {
		t.Errorf("err = %v holds an error of the driver", err)
	}
}

// TestTranslateInKeepsOtherErrors proves that only an interrupt of an ended
// context becomes the error of the context.
func TestTranslateInKeepsOtherErrors(t *testing.T) {
	t.Parallel()

	ended := func() error { return context.Canceled }
	running := func() error { return nil }

	if err := translateIn(running, sqlite3.INTERRUPT); !errors.Is(err, sqlite3.INTERRUPT) {
		t.Errorf("an interrupt with a running context = %v, want the interrupt", err)
	}

	constraint := translateIn(ended, sqlite3.CONSTRAINT)
	if !errors.Is(constraint, sqlite3.CONSTRAINT) || errors.Is(constraint, context.Canceled) {
		t.Errorf("a constraint error with an ended context = %v, want the constraint error", constraint)
	}

	if err := translateIn(ended, sqlite3.BUSY); !errors.Is(err, namespace.ErrUnavailable) {
		t.Errorf("a busy database with an ended context = %v, want ErrUnavailable", err)
	}

	if err := translateIn(ended, nil); err != nil {
		t.Errorf("no error with an ended context = %v, want nil", err)
	}
}
