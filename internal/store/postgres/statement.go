package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// errPlaceholders is the error of a statement whose placeholders are not the
// numbers 1 to the number of arguments of the call.
var errPlaceholders = errors.New("postgres: the statement and its arguments do not match")

// sqlRunner is the part of pgx.Tx, *pgxpool.Pool and *pgxpool.Conn that a
// statement runs through.
type sqlRunner interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// statement is a hand-written SQL text. It is the only way that the adapter
// runs such a text: each run reads the placeholders ($1, $2, ...) of the text
// and refuses a call unless they are the numbers 1 to the number of arguments,
// each at least once. A statement with one more argument than placeholders, or
// one fewer, then fails in the adapter before it reaches the server. A fixed
// query belongs in queries.sql; use a statement only for a query that code
// must build.
type statement struct {
	text string
}

// statementOf returns the statement of text.
func statementOf(text string) statement {
	return statement{text: text}
}

// check returns an error unless the placeholders of s are the numbers 1 to
// len(args).
func (s statement) check(args []any) error {
	used := placeholderSet(s.text)

	for n := 1; n <= max(len(args), len(used)); n++ {
		if used[n] != (n <= len(args)) {
			return fmt.Errorf("%w: the call gives %d arguments and the statement uses the placeholders %s",
				errPlaceholders, len(args), listPlaceholders(used))
		}
	}

	return nil
}

// exec runs s with args through x, as Exec does.
func (s statement) exec(ctx context.Context, x sqlRunner, args ...any) (pgconn.CommandTag, error) {
	if err := s.check(args); err != nil {
		return pgconn.CommandTag{}, err
	}

	tag, err := x.Exec(ctx, s.text, args...)
	if err != nil {
		return pgconn.CommandTag{}, fmt.Errorf("run the statement: %w", err)
	}

	return tag, nil
}

// query runs s with args through x, as Query does.
func (s statement) query(ctx context.Context, x sqlRunner, args ...any) (pgx.Rows, error) {
	if err := s.check(args); err != nil {
		return nil, err
	}

	rows, err := x.Query(ctx, s.text, args...)
	if err != nil {
		return nil, fmt.Errorf("run the query: %w", err)
	}

	return rows, nil
}

// statementRow is the row of queryRow. It holds the error of the check of the
// statement, which Scan returns, as the row of QueryRow holds the error of the
// query.
type statementRow struct {
	row pgx.Row
	err error
}

// Scan copies the columns of the row into dest, as the row of pgx does, or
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

// queryRow runs s with args through x, as QueryRow does.
func (s statement) queryRow(ctx context.Context, x sqlRunner, args ...any) statementRow {
	if err := s.check(args); err != nil {
		return statementRow{row: nil, err: err}
	}

	return statementRow{row: x.QueryRow(ctx, s.text, args...), err: nil}
}

// placeholderSet returns the set of the numbers N of the placeholders $N of the
// text. It skips the text of a quoted string or name, a dollar-quoted string
// and a comment.
func placeholderSet(text string) map[int]bool {
	used := map[int]bool{}

	for i := 0; i < len(text); {
		c := text[i]

		switch {
		case c == '\'' || c == '"':
			i = skipQuoted(text, i, c)
		case c == '-' && i+1 < len(text) && text[i+1] == '-':
			i = skipLine(text, i)
		case c == '/' && i+1 < len(text) && text[i+1] == '*':
			i = skipBlock(text, i)
		case c == '$':
			i = readDollar(text, i, used)
		default:
			i++
		}
	}

	return used
}

// readDollar reads the text that starts with a dollar sign at i: a placeholder
// $N, a dollar-quoted string $tag$ ... $tag$ or a plain dollar sign. It
// returns the index after it.
func readDollar(text string, i int, used map[int]bool) int {
	j := i + 1
	for j < len(text) && text[j] >= '0' && text[j] <= '9' {
		j++
	}

	if j > i+1 {
		n := 0
		for _, d := range text[i+1 : j] {
			n = min(n*10+int(d-'0'), maxPlaceholder)
		}

		used[n] = true

		return j
	}

	for j < len(text) && isTagByte(text[j]) {
		j++
	}

	if j < len(text) && text[j] == '$' {
		tag := text[i : j+1]
		if end := indexFrom(text, tag, j+1); end >= 0 {
			return end + len(tag)
		}

		return len(text)
	}

	return i + 1
}

// maxPlaceholder bounds the number of a placeholder that the reader keeps. The
// server accepts at most 65535 parameters.
const maxPlaceholder = 1 << 20

// skipQuoted returns the index after the quoted text that starts at i and ends
// with closer. A doubled closer is part of the text.
func skipQuoted(text string, i int, closer byte) int {
	for j := i + 1; j < len(text); j++ {
		if text[j] != closer {
			continue
		}

		if j+1 < len(text) && text[j+1] == closer {
			j++

			continue
		}

		return j + 1
	}

	return len(text)
}

// skipLine returns the index after the line comment that starts at i.
func skipLine(text string, i int) int {
	for j := i; j < len(text); j++ {
		if text[j] == '\n' {
			return j + 1
		}
	}

	return len(text)
}

// skipBlock returns the index after the block comment that starts at i. A
// block comment of PostgreSQL may hold another block comment.
func skipBlock(text string, i int) int {
	depth := 0

	for j := i; j+1 < len(text); j++ {
		switch {
		case text[j] == '/' && text[j+1] == '*':
			depth++
			j++
		case text[j] == '*' && text[j+1] == '/':
			depth--
			j++

			if depth == 0 {
				return j + 1
			}
		default:
		}
	}

	return len(text)
}

// indexFrom returns the index of the first tag in text at or after from, or -1.
func indexFrom(text, tag string, from int) int {
	for j := from; j+len(tag) <= len(text); j++ {
		if text[j:j+len(tag)] == tag {
			return j
		}
	}

	return -1
}

func isTagByte(b byte) bool {
	return b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}

// listPlaceholders returns the numbers of used in order, as text for an error.
func listPlaceholders(used map[int]bool) string {
	out := "none"

	for n := 1; n <= maxListed; n++ {
		if used[n] {
			if out == "none" {
				out = ""
			} else {
				out += ", "
			}

			out += fmt.Sprintf("$%d", n)
		}
	}

	return out
}

// maxListed is the highest number that an error lists.
const maxListed = 64
