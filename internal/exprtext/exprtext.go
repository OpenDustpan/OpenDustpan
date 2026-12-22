// Package exprtext reads the text of an expression without its syntax tree. The
// open of a profile and the expression engine use it to find the names that an
// expression reads.
package exprtext

import (
	"errors"
	"fmt"
	"strings"
)

// ErrUnclear means that the text can hide a name that the expression reads.
var ErrUnclear = errors.New("the text of the expression is not clear")

// BlankQuoted blanks the quoted strings of an expression with spaces: text
// in quotes names no path and no name outside values. A quoted span that is
// an index key (after "["), such as values["db-host"], stays: it names the
// key that the expression reads.
//
// It refuses a comment and a "\" between backticks with an error that wraps
// ErrUnclear. A quote in a comment opens no string, and a "\" between backticks
// escapes nothing. A scan that reads one of them wrongly takes a name that the
// expression reads for quoted text.
func BlankQuoted(source string) (string, error) {
	var sb strings.Builder

	sb.Grow(len(source))

	scan := quoteScan{quote: 0, escaped: false, index: false}

	for i := range len(source) {
		if err := scan.check(source[i:]); err != nil {
			return "", err
		}

		scan.step(source[i], &sb)
	}

	return sb.String(), nil
}

// quoteScan holds the quoted-string state of BlankQuoted.
type quoteScan struct {
	quote   byte
	escaped bool
	// index reports a "[" as the last byte outside a string: the next quoted
	// span is an index key.
	index bool
}

// check refuses the start of rest when it is a comment or a backslash between
// backticks.
func (q *quoteScan) check(rest string) error {
	switch {
	case q.quote == 0 && (strings.HasPrefix(rest, "//") || strings.HasPrefix(rest, "/*")):
		return fmt.Errorf("%w: remove the comment", ErrUnclear)
	case q.quote == '`' && rest[0] == '\\':
		return fmt.Errorf("%w: use \" in place of ` around a text with a \\", ErrUnclear)
	default:
		return nil
	}
}

// step writes one byte of source to sb, blanking quoted text that is not an
// index key.
func (q *quoteScan) step(c byte, sb *strings.Builder) {
	if q.quote != 0 {
		q.stepInside(c, sb)

		return
	}

	q.stepOutside(c, sb)
}

// stepInside writes one byte inside a quoted span.
func (q *quoteScan) stepInside(c byte, sb *strings.Builder) {
	if q.index {
		sb.WriteByte(c)
	} else {
		sb.WriteByte(' ')
	}

	q.quote, q.escaped = advanceQuote(q.quote, q.escaped, c)
}

// stepOutside writes one byte outside a quoted span.
func (q *quoteScan) stepOutside(c byte, sb *strings.Builder) {
	switch c {
	case '"', '\'', '`':
		q.quote, q.escaped = c, false

		if q.index {
			sb.WriteByte(c)
		} else {
			sb.WriteByte(' ')
		}
	default:
		sb.WriteByte(c)

		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			q.index = c == '['
		}
	}
}

// advanceQuote moves the quoted-string state past c: it answers the quote
// and escaped values after c.
func advanceQuote(quote byte, escaped bool, c byte) (byte, bool) {
	switch {
	case escaped:
		return quote, false
	case c == '\\':
		return quote, true
	case c == quote:
		return 0, false
	default:
		return quote, false
	}
}
