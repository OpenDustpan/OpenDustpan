package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
)

// TestPlaceholderCount sends texts with placeholders in the places where they
// are not placeholders (a string, a name, a comment) and in the forms that
// SQLite knows, as if the callers had written them by hand.
func TestPlaceholderCount(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		text string
		want int
	}{
		{"none", "SELECT 1", 0},
		{"anonymous", "SELECT ?, ?, ?", 3},
		{"numbered and reused", "UPDATE t SET a = ?2 WHERE id = ?1 AND b = ?2", 2},
		{"numbered with a gap", "SELECT ?3", 3},
		{"anonymous after numbered", "SELECT ?2, ?", 3},
		{"named", "SELECT :a, @b, $c, :a", 3},
		{"question mark in a string", "SELECT '?', ?", 1},
		{"doubled quote in a string", "SELECT 'it''s ?', ?", 1},
		{"question mark in a quoted name", `SELECT "a?b", ` + "`c?d`" + ", [e?f], ?", 1},
		{"question mark in a line comment", "SELECT 1 -- ?\n, ?", 1},
		{"question mark in a block comment", "SELECT /* ? ? */ ?", 1},
		{"unterminated string", "SELECT ?, 'abc ?", 1},
		{"unterminated block comment", "SELECT ? /* ?", 1},
		{"dollar in a JSON path string", "SELECT json_extract(a, '$.b'), ?", 1},
		{"colon without a name", "SELECT 1 : 2, ?", 1},
		{"empty", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := placeholderCount(tc.text); got != tc.want {
				t.Fatalf("placeholderCount(%q) = %d, want %d", tc.text, got, tc.want)
			}
		})
	}
}

// TestStatementCheckRefusesAMismatch checks that a statement refuses a call
// with one argument too many and one too few, and accepts the call that fits.
func TestStatementCheckRefusesAMismatch(t *testing.T) {
	t.Parallel()

	s := statementOf("UPDATE t SET a = ?2 WHERE id = ?1")

	if err := s.check([]any{1, 2}); err != nil {
		t.Fatalf("check with 2 arguments: %v", err)
	}

	for _, args := range [][]any{nil, {1}, {1, 2, 3}} {
		if err := s.check(args); !errors.Is(err, errPlaceholders) {
			t.Fatalf("check with %d arguments = %v, want errPlaceholders", len(args), err)
		}
	}
}

// errReached is the error of a call that reaches the runner of a test.
var errReached = errors.New("the call reached the runner")

// countingRunner is a sqlRunner that counts the calls that reach it.
type countingRunner struct {
	calls int
}

func (c *countingRunner) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	c.calls++

	return nil, errReached
}

func (c *countingRunner) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	c.calls++

	return nil, errReached
}

func (c *countingRunner) QueryRowContext(context.Context, string, ...any) *sql.Row {
	c.calls++

	return nil
}

// TestStatementDoesNotReachTheDriverOnAMismatch calls exec, query and queryRow
// with one argument too many and checks that no call reaches the runner and
// that each returns the error, and that the call that fits reaches it.
func TestStatementDoesNotReachTheDriverOnAMismatch(t *testing.T) {
	t.Parallel()

	var run countingRunner

	s := statementOf("UPDATE t SET a = ? WHERE id = ?")

	if _, err := s.exec(t.Context(), &run, 1, 2, 3); !errors.Is(err, errPlaceholders) {
		t.Fatalf("exec = %v, want errPlaceholders", err)
	}

	if err := queryError(t, s, &run, 1); !errors.Is(err, errPlaceholders) {
		t.Fatalf("query = %v, want errPlaceholders", err)
	}

	if err := s.queryRow(t.Context(), &run).Scan(); !errors.Is(err, errPlaceholders) {
		t.Fatalf("queryRow = %v, want errPlaceholders", err)
	}

	if run.calls != 0 {
		t.Fatalf("%d calls reached the runner, want 0", run.calls)
	}

	if _, err := s.exec(t.Context(), &run, 1, 2); !errors.Is(err, errReached) || run.calls != 1 {
		t.Fatalf("exec that fits = %v after %d calls, want the error of the runner after 1", err, run.calls)
	}
}

// queryError runs s with args through run and returns the error of the query
// or of its rows.
func queryError(t *testing.T, s statement, run sqlRunner, args ...any) error {
	t.Helper()

	rows, err := s.query(t.Context(), run, args...)
	if err != nil {
		return err
	}

	defer func() {
		if closeErr := rows.Close(); closeErr != nil {
			t.Errorf("close rows: %v", closeErr)
		}
	}()

	if rowsErr := rows.Err(); rowsErr != nil {
		return fmt.Errorf("rows: %w", rowsErr)
	}

	return nil
}
