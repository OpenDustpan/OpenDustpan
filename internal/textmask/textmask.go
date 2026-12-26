// Package textmask hides secret values in a text that is complete in memory. For a
// stream that comes in parts, the launcher has a masker of its own.
package textmask

import (
	"cmp"
	"slices"
	"strings"
)

// place is a part of a text that one or more values cover, from the byte start to
// the byte before end.
type place struct{ start, end int }

// Replace returns text with mark in place of each value of values. It hides each byte
// of each place where a value occurs, also when two values overlap, or when one value
// is the start or a part of another. Values that overlap give one mark. The order of
// values has no effect. An empty value hides nothing, and Replace does not look for
// values in the marks that it writes.
func Replace(text, mark string, values []string) string {
	var places []place
	for _, value := range values {
		places = appendPlaces(places, text, value)
	}

	if len(places) == 0 {
		return text
	}

	slices.SortFunc(places, func(a, b place) int { return cmp.Compare(a.start, b.start) })

	var out strings.Builder

	end := 0

	for _, p := range places {
		// A place that starts before the end of the last one is a part of the same mark.
		if p.start >= end {
			out.WriteString(text[end:p.start])
			out.WriteString(mark)
		}

		end = max(end, p.end)
	}

	out.WriteString(text[end:])

	return out.String()
}

// appendPlaces appends the places of value in text to places. A place where value
// overlaps itself is one place.
func appendPlaces(places []place, text, value string) []place {
	if value == "" {
		return places
	}

	first := len(places)

	for from := 0; ; {
		i := strings.Index(text[from:], value)
		if i < 0 {
			return places
		}

		start := from + i
		if last := len(places) - 1; last >= first && start < places[last].end {
			places[last].end = start + len(value)
		} else {
			places = append(places, place{start: start, end: start + len(value)})
		}

		// The next search starts one byte later, not after the value, because value can
		// start again inside itself.
		from = start + 1
	}
}
