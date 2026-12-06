package postgres

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestPlaceholderSet sends texts with dollar signs in the places where they
// are not placeholders (a string, a name, a comment, a dollar-quoted string),
// as if the callers had written them by hand.
func TestPlaceholderSet(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		text string
		want []int
	}{
		{"none", "SELECT 1", nil},
		{"in order", "SELECT $1, $2, $3", []int{1, 2, 3}},
		{"reused", "SELECT $1, $2, $1", []int{1, 2}},
		{"with a cast", "SELECT $1::text, $2::int", []int{1, 2}},
		{"with a gap", "SELECT $1, $3", []int{1, 3}},
		{"two digits", "SELECT $10", []int{10}},
		{"in a string", "SELECT '$1', $2", []int{2}},
		{"doubled quote in a string", "SELECT 'it''s $1', $2", []int{2}},
		{"in a quoted name", `SELECT "a$1b", $2`, []int{2}},
		{"in a line comment", "SELECT 1 -- $1\n, $2", []int{2}},
		{"in a block comment", "SELECT /* $1 /* $2 */ $3 */ $4", []int{4}},
		{"in a dollar-quoted string", "SELECT $$ $1 $$, $2", []int{2}},
		{"in a tagged dollar-quoted string", "SELECT $tag$ $1 $tag$, $2", []int{2}},
		{"unterminated dollar-quoted string", "SELECT $2, $x$ $1", []int{2}},
		{"plain dollar sign", "SELECT a$b, $1", []int{1}},
		{"jsonb question mark operator", "SELECT a ? 'k', $1", []int{1}},
		{"unterminated string", "SELECT $1, 'abc $2", []int{1}},
		{"huge number", "SELECT $99999999999999999999", []int{maxPlaceholder}},
		{"empty", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := slices.Sorted(maps.Keys(placeholderSet(tc.text)))
			if !slices.Equal(got, tc.want) && (len(got) != 0 || len(tc.want) != 0) {
				t.Fatalf("placeholderSet(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

// TestStatementCheckRefusesAMismatch checks that a statement refuses a call
// with one argument too many, one too few, and a gap in the numbers, and
// accepts the call that fits.
func TestStatementCheckRefusesAMismatch(t *testing.T) {
	t.Parallel()

	s := statementOf("UPDATE t SET a = $2 WHERE id = $1 AND b = $2")

	if err := s.check([]any{1, 2}); err != nil {
		t.Fatalf("check with 2 arguments: %v", err)
	}

	for _, args := range [][]any{nil, {1}, {1, 2, 3}} {
		if err := s.check(args); !errors.Is(err, errPlaceholders) {
			t.Fatalf("check with %d arguments = %v, want errPlaceholders", len(args), err)
		}
	}

	if err := statementOf("SELECT $1, $3").check([]any{1, 2, 3}); !errors.Is(err, errPlaceholders) {
		t.Fatalf("check of a statement with a gap = %v, want errPlaceholders", err)
	}
}

// errReached is the error of a call that reaches the runner of a test.
var errReached = errors.New("the call reached the runner")

// countingRunner is a sqlRunner that counts the calls that reach it.
type countingRunner struct {
	calls int
}

func (c *countingRunner) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	c.calls++

	return pgconn.CommandTag{}, errReached
}

func (c *countingRunner) Query(context.Context, string, ...any) (pgx.Rows, error) {
	c.calls++

	return nil, errReached
}

func (c *countingRunner) QueryRow(context.Context, string, ...any) pgx.Row {
	c.calls++

	return nil
}

// TestStatementDoesNotReachTheServerOnAMismatch calls exec, query and queryRow
// with one argument too many and checks that no call reaches the runner and
// that each returns the error, and that the call that fits reaches it.
func TestStatementDoesNotReachTheServerOnAMismatch(t *testing.T) {
	t.Parallel()

	var run countingRunner

	s := statementOf("UPDATE t SET a = $1 WHERE id = $2")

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

	defer rows.Close()

	if err := rows.Err(); err != nil {
		return fmt.Errorf("rows: %w", err)
	}

	return nil
}
