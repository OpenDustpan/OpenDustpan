// Package textmask hides secret values in a text that is complete in memory. For a
// stream that comes in parts, the launcher has a masker of its own.
package textmask

import (
	"slices"
	"strings"
)

// Replace returns text with mark in place of each value of values. It hides each byte
// of each place where a value occurs, also when two values overlap, or when one value
// is the start or a part of another. Values that overlap give one mark. The order of
// values has no effect. An empty value hides nothing, and Replace does not look for
// values in the marks that it writes.
//
// The time grows with the length of text times the number of values, but not with the
// number of places or with their overlap. The memory grows with the length of text, of
// the longest value and of the result.
func Replace(text, mark string, values []string) string {
	// ends holds, for each byte of text, the end of the longest value that starts
	// there, or 0. It is nil until a value occurs.
	var ends []int

	// The same value two times has the same places, so it is searched for one time.
	for _, value := range slices.Compact(slices.Sorted(slices.Values(values))) {
		ends = markPlaces(ends, text, value)
	}

	if ends == nil {
		return text
	}

	var out strings.Builder

	// kept is the end of the last hidden part. The text after it is not written yet.
	kept := 0

	for start, end := range ends {
		if end == 0 {
			continue
		}

		// A place that starts before the end of the hidden part belongs to the same mark.
		if start >= kept {
			out.WriteString(text[kept:start])
			out.WriteString(mark)
		}

		kept = max(kept, end)
	}

	out.WriteString(text[kept:])

	return out.String()
}

// markPlaces sets in ends the end of each place of value in text, and returns ends. It
// reads each byte of text a constant number of times on average, also when value
// overlaps itself.
func markPlaces(ends []int, text, value string) []int {
	if value == "" {
		return ends
	}

	first := strings.Index(text, value)
	if first < 0 {
		return ends
	}

	if ends == nil {
		ends = make([]int, len(text))
	}

	borders := bordersOf(value)
	matched := 0

	for i := first; i < len(text); i++ {
		matched = advance(value, borders, matched, text[i])
		if matched == len(value) {
			start := i + 1 - len(value)
			ends[start] = max(ends[start], i+1)
		}
	}

	return ends
}

// bordersOf returns, for each length n from 1 to len(value), the length of the longest
// text that is the start and the end of value[:n] and is shorter than n. The item of n
// is at n-1.
func bordersOf(value string) []int {
	borders := make([]int, len(value))
	for i := 1; i < len(value); i++ {
		borders[i] = advance(value, borders, borders[i-1], value[i])
	}

	return borders
}

// advance returns how many bytes of the start of value match after the byte b, when
// matched bytes matched before it.
func advance(value string, borders []int, matched int, b byte) int {
	for matched > 0 && (matched == len(value) || value[matched] != b) {
		matched = borders[matched-1]
	}

	if value[matched] == b {
		matched++
	}

	return matched
}
