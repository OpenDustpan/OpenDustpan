package cli

import (
	"slices"
	"strings"
)

const (
	// closestDistance is the most edits between a text and the name that a hint
	// answers for it.
	closestDistance = 2
	// closestPrefix is the least length of a name that a hint answers for a text
	// that only starts with it.
	closestPrefix = 4
)

// DidYouMean answers a hint that names the one of names that is closest to text,
// or no text. text comes from outside and can be a secret in the wrong place, so
// the hint never holds a part of it: it holds a declared name only. prefix goes
// before the name.
func DidYouMean(text, prefix string, names []string) string {
	if name := closest(text, names); name != "" {
		return ": did you mean " + prefix + name
	}

	return ""
}

// closest answers the one of names that is closest to the first word of text,
// or "". A name is close when at most closestDistance edits make it from the
// word, or when the word starts with it, for example database for
// databasepostgres. The nearest name wins, then the longest prefix.
func closest(text string, names []string) string {
	word := text
	if end := strings.IndexFunc(text, func(r rune) bool { return !nameRune(r) }); end >= 0 {
		word = text[:end]
	}

	best, bestDistance := "", closestDistance+1

	for _, name := range slices.Sorted(slices.Values(names)) {
		// A short name is a few edits from each short word, so the hint for
		// it needs a closer word.
		if d := editDistance(word, name); d < bestDistance && d*closestPrefix <= len(name)+1 {
			best, bestDistance = name, d
		}
	}

	if best != "" {
		return best
	}

	for _, name := range names {
		if len(name) >= closestPrefix && len(name) > len(best) && strings.HasPrefix(word, name) {
			best = name
		}
	}

	return best
}

// nameRune reports whether r can stand in the name of a flag, a key or a
// command.
func nameRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.'
}

// editDistance answers the number of characters to add, remove or replace to
// make b from a. A word that is much longer than b answers the difference of the
// lengths, so a long text costs nothing.
func editDistance(a, b string) int {
	if diff := len(a) - len(b); diff > closestDistance || diff < -closestDistance {
		return max(diff, -diff)
	}

	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}

	for i := range len(a) {
		previous := row[0]
		row[0] = i + 1

		for j := range len(b) {
			cost := 1
			if a[i] == b[j] {
				cost = 0
			}

			next := min(row[j+1]+1, row[j]+1, previous+cost)
			previous, row[j+1] = row[j+1], next
		}
	}

	return row[len(b)]
}
