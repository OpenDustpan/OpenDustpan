package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// pgError returns a server error with the SQLSTATE code.
func pgError(code string) *pgconn.PgError {
	e := new(pgconn.PgError)
	e.Code = code

	return e
}

// translateCase is one error and the class that translate must give it. An
// empty class means that the error passes through.
type translateCase struct {
	name string
	err  error
	want storeerr.Class
}

// translateCases returns the table of TestTranslate. connectErr is a real
// connect error.
func translateCases(connectErr error) []translateCase {
	dialErr := &net.OpError{Op: "dial", Net: "tcp", Source: nil, Addr: nil, Err: syscall.ECONNREFUSED}

	return []translateCase{
		{"connect error", connectErr, storeerr.ConnectionFailed},
		{"dial error", fmt.Errorf("query: %w", dialErr), storeerr.ConnectionFailed},
		{"connection reset", fmt.Errorf("query: %w", syscall.ECONNRESET), storeerr.ConnectionFailed},
		{"conn closed in a statement", fmt.Errorf("commit: %w", pgconn.ErrConnClosed), storeerr.ConnectionFailed},
		{"unexpected eof", fmt.Errorf("query: %w", io.ErrUnexpectedEOF), storeerr.ConnectionFailed},
		{"connection exception", pgError("08000"), storeerr.ConnectionFailed},
		{"unable to establish", pgError("08001"), storeerr.ConnectionFailed},
		{"connection does not exist", pgError("08003"), storeerr.ConnectionFailed},
		{"establishment rejected", pgError("08004"), storeerr.ConnectionFailed},
		{"connection failure", pgError("08006"), storeerr.ConnectionFailed},
		{"transaction resolution unknown", pgError("08007"), storeerr.ConnectionFailed},
		{"too many connections", pgError("53300"), storeerr.Capacity},
		{"protocol violation is a bug", pgError("08P01"), ""},
		{"out of memory stays an error", pgError("53200"), ""},
		{"disk full stays an error", pgError("53100"), ""},
		{"admin shutdown", pgError("57P01"), storeerr.Shutdown},
		{"crash shutdown", pgError("57P02"), storeerr.Shutdown},
		{"cannot connect now", pgError("57P03"), storeerr.Shutdown},
		{"read only transaction", pgError("25006"), storeerr.ReadOnly},
		{"statement timeout", pgError("57014"), storeerr.StatementTimeout},
		{"transaction timeout", pgError("25P04"), storeerr.TransactionTimeout},
		{"wrapped class", fmt.Errorf("transaction: %w", pgError("57P01")), storeerr.Shutdown},
		{"unique violation", pgError("23505"), ""},
		{"similar prefix", pgError("0A000"), ""},
		{"no rows", pgx.ErrNoRows, ""},
		{"canceled", context.Canceled, ""},
		{"caller deadline", context.DeadlineExceeded, ""},
	}
}

func TestTranslate(t *testing.T) {
	t.Parallel()

	// A real connect error: nothing listens on port 1.
	_, connectErr := pgconn.Connect(t.Context(), "postgres://u@127.0.0.1:1/d?sslmode=disable&connect_timeout=2")

	if asConnect, ok := errors.AsType[*pgconn.ConnectError](connectErr); !ok || asConnect == nil {
		t.Fatalf("connect to a closed port: err = %v, want a ConnectError", connectErr)
	}

	for _, tc := range translateCases(connectErr) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			checkTranslation(t, tc)
		})
	}

	if got := translate(nil); got != nil {
		t.Fatalf("translate(nil) = %v, want nil", got)
	}
}

// TestTranslateAfterTheCallerEnded checks that a connection that pgx closed for
// the canceled context of the caller is not an outage. An error of another kind
// keeps its class, and so does a closed connection while the caller waits.
func TestTranslateAfterTheCallerEnded(t *testing.T) {
	t.Parallel()

	closed := fmt.Errorf("roll back: %w", pgconn.ErrConnClosed)

	for _, tc := range []struct {
		name   string
		ended  error
		err    error
		outage bool
	}{
		{"closed after a cancel", context.Canceled, closed, false},
		{"closed after the deadline of the caller", context.DeadlineExceeded, closed, false},
		{"closed while the caller waits", nil, closed, true},
		{"shutdown after a cancel", context.Canceled, pgError("57P01"), true},
		{"reset after a cancel", context.Canceled, syscall.ECONNRESET, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// The wrapper ended its own bounded context: that is not the caller.
			end := callEnd{
				bounded: func() error { return context.Canceled }, caller: func() error { return tc.ended },
			}

			for _, got := range []error{translateFor(tc.ended, tc.err), translateIn(end, tc.err)} {
				if !errors.Is(got, tc.err) || errors.Is(got, namespace.ErrUnavailable) != tc.outage {
					t.Fatalf("translate = %v, want the same error and outage %t", got, tc.outage)
				}

				if again := translate(got); errors.Is(again, namespace.ErrUnavailable) != tc.outage {
					t.Fatalf("a second translate = %v, want outage %t", again, tc.outage)
				}
			}
		})
	}

	if translateFor(context.Canceled, nil) != nil {
		t.Fatal("translateFor of no error gives an error")
	}
}

// closedRunner is a connection that the server closed while it sent the rows.
type closedRunner struct{ dbRunner }

func (closedRunner) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return closedRows{Rows: nil}, nil
}

// closedRows has no row and ends with a closed connection.
type closedRows struct{ pgx.Rows }

func (closedRows) Next() bool { return false }
func (closedRows) Err() error { return pgconn.ErrConnClosed }

// TestClosedConnectionInARowReadIsAnOutage checks that a read of rows that the
// server cuts is an outage while the caller waits. The wrapper ends its own
// bounded context at the last row, and that is not the end of the caller.
func TestClosedConnectionInARowReadIsAnOutage(t *testing.T) {
	t.Parallel()

	g := guardedDB{
		inner: closedRunner{dbRunner: nil}, rt: roundTrip{deadline: 0, watch: nil, readOnlyTx: false, full: nil},
	}

	rows, err := statementOf("SELECT 1").query(t.Context(), g)
	if err != nil {
		t.Fatalf("query: %v", err)
	}

	for rows.Next() {
		t.Fatal("the closed connection gives a row")
	}

	if err = rows.Err(); !errors.Is(err, namespace.ErrUnavailable) {
		t.Fatalf("Err = %v, want an outage", err)
	}
}

// TestDeadlineOfTheCallerIsNoOutage runs a statement past the deadline of the
// caller on a real connection. pgx closes the connection, so the rollback, a
// later statement and a later read find it closed. No error reads as an outage.
func TestDeadlineOfTheCallerIsNoOutage(t *testing.T) {
	t.Parallel()

	const wait = 300 * time.Millisecond

	sleep := statementOf("SELECT pg_sleep(30)")

	t.Run("long path", func(t *testing.T) {
		t.Parallel()

		s := longTestStore(t, testURL(t), nil)

		ctx, cancel := context.WithTimeout(t.Context(), wait)
		defer cancel()

		err := s.inLongTx(ctx, backupBound(), defaultTx(), func(tx pgx.Tx) error {
			_, sleepErr := sleep.exec(ctx, tx)

			return sleepErr
		})
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, namespace.ErrUnavailable) {
			t.Fatalf("inLongTx = %v, want the deadline of the caller and no outage", err)
		}
	})

	t.Run("guarded transaction", func(t *testing.T) {
		t.Parallel()

		g := guardedPool{
			pool: longTestStore(t, testURL(t), nil).pool,
			rt:   roundTrip{deadline: 0, watch: nil, readOnlyTx: false, full: nil},
		}

		ctx, cancel := context.WithTimeout(t.Context(), wait)
		defer cancel()

		tx, err := g.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}

		_, sleepErr := sleep.exec(ctx, tx)
		_, laterErr := sleep.exec(ctx, tx)
		_, readErr := readWritable(ctx, tx, readStateSQL, nil, "")

		for step, got := range map[string]error{
			"statement": sleepErr, "later statement": laterErr, "read of the state": readErr, "rollback": tx.Rollback(ctx),
		} {
			if got == nil || errors.Is(got, namespace.ErrUnavailable) {
				t.Errorf("%s = %v, want an error that is no outage", step, got)
			}
		}
	})
}

// checkTranslation checks the answer of translate for one case.
func checkTranslation(t *testing.T, tc translateCase) {
	t.Helper()

	got := translate(tc.err)

	if tc.want == "" {
		if !errors.Is(got, tc.err) || errors.Is(got, namespace.ErrUnavailable) {
			t.Fatalf("translate(%v) = %v, want the same error and no ErrUnavailable", tc.err, got)
		}

		return
	}

	var unavailable *storeerr.Error
	if !errors.As(got, &unavailable) || !errors.Is(got, namespace.ErrUnavailable) || unavailable.Class() != tc.want {
		t.Fatalf("translate(%v) = %v, want ErrUnavailable of class %q", tc.err, got, tc.want)
	}

	if !errors.Is(got, tc.err) {
		t.Fatalf("translate(%v) lost the driver error", tc.err)
	}

	if errors.Is(got, namespace.ErrUnreachable) != tc.want.Unreachable() {
		t.Fatalf("translate(%v) wraps ErrUnreachable = %t, want %t", tc.err, !tc.want.Unreachable(),
			tc.want.Unreachable())
	}

	if again := translate(got); !errors.Is(again, got) || again.Error() != got.Error() {
		t.Fatalf("translate twice wrapped the error again: %v", again)
	}
}
