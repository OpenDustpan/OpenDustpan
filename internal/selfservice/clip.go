package selfservice

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// The limits of the text of the end of a revision.
const (
	// MaxReasonBytes is the longest reason of a revision.
	MaxReasonBytes = 64 << 10
	// MaxFailureMessageBytes is the longest message of a failure.
	MaxFailureMessageBytes = 4 << 10
	// MaxFailureNameBytes is the longest input and the longest code of a
	// failure.
	MaxFailureNameBytes = 1 << 10
	// MaxFailuresBytes is the longest JSON of the failures of a revision.
	MaxFailuresBytes = 64 << 10
)

// The room of the last failure of ClipFailures, which counts the others.
const cutFailureBytes = 256

const (
	// clipMark is the end of a text that the store cut.
	clipMark = " [cut]"
	// notText replaces each part of a text that is not UTF-8, and each NUL.
	notText = "\uFFFD"
)

// ClipReason returns reason as text that each store can hold. U+FFFD replaces
// each NUL and each part that is not UTF-8. A reason above MaxReasonBytes
// keeps its start, with the mark " [cut]". A reason is a diagnostic of a job
// or an executor. A refusal of it would keep the revision in flight.
//
// ClipReason does not make a reason fit for an audit entry:
// audit.ValidateReason has a much lower limit, and it refuses each hidden
// character, also a line break. So the caller makes another text for the entry.
func ClipReason(reason string) string {
	return clip(reason, MaxReasonBytes)
}

// ClipFailures returns failures as text that each store can hold, for the
// reason that ClipReason gives. It treats each field as ClipReason does, with
// the limits MaxFailureNameBytes and MaxFailureMessageBytes. When the JSON of
// the failures is above MaxFailuresBytes, it keeps the first ones. The last
// failure then has the code FailureCut and says how many are not in the list.
func ClipFailures(failures []Failure) []Failure {
	var out []Failure

	size := len("[]")

	for i, f := range failures {
		f = Failure{
			Input:   clip(f.Input, MaxFailureNameBytes),
			Code:    FailureCode(clip(string(f.Code), MaxFailureNameBytes)),
			Message: clip(f.Message, MaxFailureMessageBytes),
		}

		size += jsonBytes(&f) + len(",")
		if size > MaxFailuresBytes-cutFailureBytes {
			return append(out, Failure{
				Input: "", Code: FailureCut,
				Message: fmt.Sprintf("%d more failures are not in this list.", len(failures)-i),
			})
		}

		out = append(out, f)
	}

	return out
}

// jsonBytes returns the size of the JSON of f, with each escape that a store
// can use.
func jsonBytes(f *Failure) int {
	doc, err := json.Marshal(f)
	if err != nil {
		return MaxFailuresBytes
	}

	return len(doc)
}

// clip returns s as valid text with no NUL, of at most limit bytes.
func clip(s string, limit int) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, notText), "\x00", notText)
	if len(s) <= limit {
		return s
	}

	n := limit - len(clipMark)
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}

	return s[:n] + clipMark
}
