package devstrip

import "context"

// Statement is the text of a statement of the strip. Its placeholder is "?".
// The text comes from this package only: a table or a condition is a fixed
// text of the code (the lists classes, steps and dangling, and the fragments of
// Dialect), never a value of the staged file or of a request. A Querier gets a
// Statement, and counts its placeholders against the arguments of the call.
type Statement struct {
	text string
}

// statementOf returns the Statement of text.
func statementOf(text string) Statement {
	return Statement{text: text}
}

// Text returns the SQL text of s.
func (s Statement) Text() string {
	return s.text
}

// exec runs s with args through q and returns the count of changed rows.
func (s Statement) exec(ctx context.Context, q Querier, args ...any) (int64, error) {
	return q.Run(ctx, s, args...)
}

// rowCursor holds the Rows of a query. It is a struct, so that query returns no
// interface.
type rowCursor struct {
	Rows
}

// query runs s with args through q and returns its rows.
func (s Statement) query(ctx context.Context, q Querier, args ...any) (rowCursor, error) {
	rows, err := q.Read(ctx, s, args...)

	return rowCursor{Rows: rows}, err
}
