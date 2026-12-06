package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
)

// errPlaceholders is the error of a statement whose number of placeholders is
// not the number of arguments of the call.
var errPlaceholders = errors.New("sqlite: the statement and its arguments do not match")

// execRunner, queryRunner and rowRunner are the parts of *sql.DB, *sql.Tx and
// *sql.Conn that a statement runs through. A caller that reads one row (the
// interface rowRunner) needs no ExecContext.
type (
	execRunner interface {
		ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	}
	queryRunner interface {
		QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	}
	rowRunner interface {
		QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	}
)

// statement is a hand-written SQL text. It is the only way that the adapter
// runs such a text: each run counts the placeholders of the text and refuses a
// call whose number of arguments is not that count, so that a statement with
// one more argument than placeholders, or one fewer, fails in the adapter
// before it reaches the driver. A fixed query belongs in queries.sql; use a
// statement only for a query that code must build.
type statement struct {
	text string
}

// statementOf returns the statement of text.
func statementOf(text string) statement {
	return statement{text: text}
}

// check returns an error unless the number of placeholders of s is the number
// of arguments, args.
func (s statement) check(args []any) error {
	want := placeholderCount(s.text)
	if want != len(args) {
		return fmt.Errorf("%w: the statement has %d placeholders and the call gives %d arguments",
			errPlaceholders, want, len(args))
	}

	return nil
}

// exec runs s with args through x, as ExecContext does.
func (s statement) exec(ctx context.Context, x execRunner, args ...any) (sql.Result, error) {
	if err := s.check(args); err != nil {
		return nil, err
	}

	res, err := x.ExecContext(ctx, s.text, args...)
	if err != nil {
		return nil, fmt.Errorf("run the statement: %w", err)
	}

	return res, nil
}

// query runs s with args through x, as QueryContext does.
func (s statement) query(ctx context.Context, x queryRunner, args ...any) (*sql.Rows, error) {
	if err := s.check(args); err != nil {
		return nil, err
	}

	rows, err := x.QueryContext(ctx, s.text, args...)
	if err != nil {
		return nil, fmt.Errorf("run the query: %w", err)
	}

	return rows, nil
}

// forwardConnExec, forwardConnQuery, forwardStmtExec and forwardStmtQuery are
// for the guarded wrappers of unavailable.go only. They forward the text and the
// arguments of a caller that is already checked: a statement counted them, or
// sqlc generated the query. Nothing else may call them. A new caller runs a
// statement.
func forwardConnExec(
	ctx context.Context, x driver.ExecerContext, query string, args []driver.NamedValue,
) (driver.Result, error) {
	res, err := x.ExecContext(ctx, query, args)
	if err != nil {
		// database/sql compares this error with ==, so it must not be wrapped.
		if errors.Is(err, driver.ErrSkip) {
			return nil, driver.ErrSkip
		}

		return nil, fmt.Errorf("forward the statement: %w", err)
	}

	return res, nil
}

func forwardConnQuery(
	ctx context.Context, x driver.QueryerContext, query string, args []driver.NamedValue,
) (driver.Rows, error) {
	rows, err := x.QueryContext(ctx, query, args)
	if err != nil {
		// database/sql compares this error with ==, so it must not be wrapped.
		if errors.Is(err, driver.ErrSkip) {
			return nil, driver.ErrSkip
		}

		return nil, fmt.Errorf("forward the query: %w", err)
	}

	return rows, nil
}

// forwardConnPrepare forwards a prepare of a caller that is already checked, for
// the same wrapper and with the same rule.
func forwardConnPrepare(ctx context.Context, x driver.ConnPrepareContext, query string) (driver.Stmt, error) {
	st, err := x.PrepareContext(ctx, query)
	if err != nil {
		// database/sql compares this error with ==, so it must not be wrapped.
		if errors.Is(err, driver.ErrSkip) {
			return nil, driver.ErrSkip
		}

		return nil, fmt.Errorf("forward the prepare: %w", err)
	}

	return st, nil
}

func forwardStmtExec(ctx context.Context, x driver.StmtExecContext, args []driver.NamedValue) (driver.Result, error) {
	res, err := x.ExecContext(ctx, args)
	if err != nil {
		// database/sql compares this error with ==, so it must not be wrapped.
		if errors.Is(err, driver.ErrSkip) {
			return nil, driver.ErrSkip
		}

		return nil, fmt.Errorf("forward the prepared statement: %w", err)
	}

	return res, nil
}

func forwardStmtQuery(ctx context.Context, x driver.StmtQueryContext, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := x.QueryContext(ctx, args)
	if err != nil {
		// database/sql compares this error with ==, so it must not be wrapped.
		if errors.Is(err, driver.ErrSkip) {
			return nil, driver.ErrSkip
		}

		return nil, fmt.Errorf("forward the prepared query: %w", err)
	}

	return rows, nil
}

// statementRow is the row of queryRow. It holds the error of the check of the
// statement, which Scan returns, as the row of QueryRowContext holds the error
// of the query.
type statementRow struct {
	row *sql.Row
	err error
}

// Scan copies the columns of the row into dest, as (*sql.Row).Scan does, or
// returns the error of the check of the statement.
func (r statementRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}

	if err := r.row.Scan(dest...); err != nil {
		return fmt.Errorf("scan the row: %w", err)
	}

	return nil
}

// queryRow runs s with args through x, as QueryRowContext does.
func (s statement) queryRow(ctx context.Context, x rowRunner, args ...any) statementRow {
	if err := s.check(args); err != nil {
		return statementRow{row: nil, err: err}
	}

	return statementRow{row: x.QueryRowContext(ctx, s.text, args...), err: nil}
}

// placeholderCount returns the number of parameters of the SQLite text: the
// highest index among its anonymous (?), numbered (?NNN) and named (:name,
// @name, $name) placeholders, as SQLite counts them. The count skips the text
// of a quoted string or name and a comment.
func placeholderCount(text string) int {
	var (
		highest int
		names   = map[string]bool{}
	)

	for i := 0; i < len(text); {
		if next, ok := skipLiteral(text, i); ok {
			i = next

			continue
		}

		switch c := text[i]; {
		case c == '?':
			q := readQuestion(text, i)
			i = q.end

			if q.number == 0 {
				highest++
			} else {
				highest = max(highest, q.number)
			}
		case (c == ':' || c == '@' || c == '$') && i+1 < len(text) && isNameStart(text[i+1]):
			var name string

			i, name = readName(text, i)
			if !names[name] {
				names[name] = true
				highest++
			}
		default:
			i++
		}
	}

	return highest
}

// skipLiteral returns the index after the quoted text or the comment that
// starts at i, and true. It returns false when no such text starts at i.
func skipLiteral(text string, i int) (int, bool) {
	c := text[i]
	next := byte(0)

	if i+1 < len(text) {
		next = text[i+1]
	}

	switch {
	case c == '\'' || c == '"' || c == '`':
		return skipQuoted(text, i, c), true
	case c == '[':
		return skipQuoted(text, i, ']'), true
	case c == '-' && next == '-':
		return skipLine(text, i), true
	case c == '/' && next == '*':
		return skipBlock(text, i), true
	default:
		return i, false
	}
}

// question is a placeholder that starts with a question mark: the index after
// it, and its number, or 0 for an anonymous one.
type question struct {
	end    int
	number int
}

// readQuestion reads the placeholder that starts with the question mark at i.
func readQuestion(text string, i int) question {
	i++

	start := i
	for i < len(text) && text[i] >= '0' && text[i] <= '9' {
		i++
	}

	n, err := strconv.Atoi(text[start:i])
	if err != nil {
		return question{end: i, number: 0}
	}

	return question{end: i, number: n}
}

// readName reads the named placeholder that starts at i. It returns the index
// after it and its name with the sign.
func readName(text string, i int) (int, string) {
	start := i
	i++

	for i < len(text) && isNameByte(text[i]) {
		i++
	}

	return i, text[start:i]
}

// skipQuoted returns the index after the quoted text that starts at i and ends
// with closer. A doubled closer is part of the text, except for a bracket name.
func skipQuoted(text string, i int, closer byte) int {
	for j := i + 1; j < len(text); j++ {
		if text[j] != closer {
			continue
		}

		if closer != ']' && j+1 < len(text) && text[j+1] == closer {
			j++

			continue
		}

		return j + 1
	}

	return len(text)
}

// skipLine returns the index of the end of the line comment that starts at i.
func skipLine(text string, i int) int {
	for j := i; j < len(text); j++ {
		if text[j] == '\n' {
			return j + 1
		}
	}

	return len(text)
}

// skipBlock returns the index after the block comment that starts at i.
func skipBlock(text string, i int) int {
	for j := i + len("/*"); j+1 < len(text); j++ {
		if text[j] == '*' && text[j+1] == '/' {
			return j + len("*/")
		}
	}

	return len(text)
}

func isNameStart(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func isNameByte(b byte) bool {
	return isNameStart(b) || b >= '0' && b <= '9'
}
