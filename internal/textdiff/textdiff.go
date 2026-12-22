// Package textdiff compares two texts line by line, with the Myers
// algorithm. It answers the lines of both texts, each marked as kept, removed
// or added, in order. It reads no file and holds no state.
package textdiff

import (
	"slices"
	"strings"
)

// Op is what a line of a diff does.
type Op byte

// The ops of a line.
const (
	// Keep is a line in both texts.
	Keep Op = ' '
	// Remove is a line of the old text only.
	Remove Op = '-'
	// Add is a line of the new text only.
	Add Op = '+'
)

// Line is one line of a diff, with no line end.
type Line struct {
	Op   Op
	Text string
}

// MaxEdits is the largest number of removed and added lines that Lines
// computes. A diff with more edits answers each old line removed, then each
// new line added, so the time and the memory of a diff stay bounded for any
// input: at most about MaxEdits*MaxEdits integers.
const MaxEdits = 1000

// Lines answers the diff of the old text a and the new text b, line by line.
// A text that ends with a line end has no empty last line.
func Lines(a, b string) []Line {
	x, y := split(a), split(b)

	if script, ok := shortest(x, y); ok {
		return script
	}

	out := make([]Line, 0, len(x)+len(y))
	for _, l := range x {
		out = append(out, Line{Op: Remove, Text: l})
	}

	for _, l := range y {
		out = append(out, Line{Op: Add, Text: l})
	}

	return out
}

// Unified answers the diff of a and b as text: each line starts with " ",
// "-" or "+", and ends with a line end. Two equal texts answer "".
func Unified(a, b string) string {
	lines := Lines(a, b)

	var sb strings.Builder

	changed := false

	for _, l := range lines {
		if l.Op != Keep {
			changed = true
		}

		sb.WriteByte(byte(l.Op))
		sb.WriteString(l.Text)
		sb.WriteByte('\n')
	}

	if !changed {
		return ""
	}

	return sb.String()
}

func split(s string) []string {
	if s == "" {
		return []string{}
	}

	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

// shortest runs the Myers algorithm on x and y. It answers false when the
// shortest edit script has more than MaxEdits edits.
func shortest(x, y []string) ([]Line, bool) {
	limit := min(len(x)+len(y), MaxEdits)
	offset := limit + 1
	// v holds the furthest point of each diagonal from -limit-1 to limit+1.
	v := make([]int, 2*offset+1)
	trace := make([][]int, 0, limit+1)

	for d := 0; d <= limit; d++ {
		// The step d reads only the diagonals from -d-1 to d+1.
		trace = append(trace, append([]int(nil), v[offset-d-1:offset+d+2]...))

		if step(x, y, v[offset-d-1:offset+d+2], d) {
			return backtrack(x, y, trace), true
		}
	}

	return nil, false
}

// step runs the step d of the Myers algorithm on the diagonals w, which
// start at the diagonal -d-1. It answers true when a path reaches the end of
// both texts.
func step(x, y []string, w []int, d int) bool {
	// index answers the place of the diagonal k in w.
	index := func(k int) int { return k + d + 1 }

	for k := -d; k <= d; k += 2 {
		i := w[index(k-1)] + 1
		if k == -d || (k != d && w[index(k-1)] < w[index(k+1)]) {
			i = w[index(k+1)]
		}

		j := i - k
		for i < len(x) && j < len(y) && x[i] == y[j] {
			i++
			j++
		}

		w[index(k)] = i

		if i >= len(x) && j >= len(y) {
			return true
		}
	}

	return false
}

// backtrack walks the trace of shortest from the end, and answers the lines
// in order. trace[d] holds the furthest points before the step d, on the
// diagonals from -d-1 to d+1.
func backtrack(x, y []string, trace [][]int) []Line {
	i, j := len(x), len(y)

	var rev []Line

	for d, v := range slices.Backward(trace) {
		// trace[d] starts at the diagonal -d-1.
		at := func(k int) int { return v[k+d+1] }
		k := i - j

		prevK := k - 1
		if k == -d || (k != d && at(k-1) < at(k+1)) {
			prevK = k + 1
		}

		prevI := at(prevK)
		prevJ := prevI - prevK

		for i > prevI && j > prevJ {
			i--
			j--
			rev = append(rev, Line{Op: Keep, Text: x[i]})
		}

		if d == 0 {
			break
		}

		if i > prevI {
			rev = append(rev, Line{Op: Remove, Text: x[prevI]})
		} else {
			rev = append(rev, Line{Op: Add, Text: y[prevJ]})
		}

		i, j = prevI, prevJ
	}

	slices.Reverse(rev)

	return rev
}
