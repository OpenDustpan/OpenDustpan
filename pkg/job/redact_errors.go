package job

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ErrOtherRedaction reports a redaction of a log version that an earlier
// redaction replaced with another text. The redaction replaced no text in the
// current version. The old version is redacted.
var ErrOtherRedaction = errors.New("another redaction replaced this log version")

// maxUnmatchedPositions is the most positions that an UnmatchedError names.
const maxUnmatchedPositions = 10

// UnmatchedError reports a redaction with substitutions whose match is not in
// the log. The redaction changed nothing. It is an ErrInvalid (errors.Is is
// true for both). It never holds the text of a match.
type UnmatchedError struct {
	// Positions are the positions of these substitutions in the request, in
	// order. The first substitution is 1. It holds at most 10 positions.
	Positions []int
	// Unmatched is the count of all these substitutions.
	Unmatched int
	// Sent is the count of the substitutions of the request.
	Sent int
}

// Error names the positions and what to do.
func (e *UnmatchedError) Error() string {
	const next = " nothing in the log, and the log did not change; read the log again and send only text that it holds"

	if e.Unmatched == 1 && len(e.Positions) == 1 {
		return fmt.Sprintf("substitution %d of %d matches", e.Positions[0], e.Sent) + next
	}

	named := make([]string, 0, len(e.Positions))
	for _, p := range e.Positions {
		named = append(named, strconv.Itoa(p))
	}

	more := ""
	if rest := e.Unmatched - len(e.Positions); rest > 0 {
		more = fmt.Sprintf(" and %d more", rest)
	}

	return fmt.Sprintf("substitutions %s%s of %d match", strings.Join(named, ", "), more, e.Sent) + next
}

// Unwrap returns ErrInvalid.
func (*UnmatchedError) Unwrap() error { return ErrInvalid }
