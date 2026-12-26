package textmask_test

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/textmask"
)

const mark = "[mark]"

func TestReplace(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		values []string
		text   string
		want   string
	}{
		{"no value", nil, "plain", "plain"},
		{"empty value", []string{""}, "plain", "plain"},
		{"empty text", []string{"abcd"}, "", ""},
		{"whole text", []string{"abcd"}, "abcd", "[mark]"},
		{"twice", []string{"abcd"}, "abcd, abcd", "[mark], [mark]"},
		{"side by side", []string{"abcd", "efgh"}, "abcdefgh", "[mark][mark]"},
		{"one starts with another", []string{"admin", "admin-x9"}, "a admin-x9 admin", "a [mark] [mark]"},
		{"three in a chain", []string{"ab", "abcd", "abcdef"}, "abcdef abcde ab", "[mark] [mark]e [mark]"},
		{"one inside another", []string{"cd", "abcdef"}, "abcdef abcde", "[mark] ab[mark]e"},
		{"the end of one is the start of the next", []string{"abcd", "cdef"}, "xabcdefx", "x[mark]x"},
		{"three overlap in a row", []string{"abcd", "defg", "ghij"}, "xabcdefghijx", "x[mark]x"},
		{"one overlaps itself", []string{"abab"}, "ababab ab", "[mark] ab"},
		{"a value that is in the mark", []string{"abcd", "mark"}, "abcd", "[mark]"},
		{"bytes that are not text", []string{"\x00\xff", "\xff\xfe"}, "a\x00\xff\xfeb", "a[mark]b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reversed := slices.Clone(tc.values)
			slices.Reverse(reversed)

			for _, values := range [][]string{tc.values, reversed} {
				if got := textmask.Replace(tc.text, mark, values); got != tc.want {
					t.Errorf("Replace(%q, %q) = %q, want %q", tc.text, values, got, tc.want)
				}
			}
		})
	}
}

// TestReplaceHidesEachValueInARandomText compares Replace with a simple model, for
// random values of two letters, so that they overlap often.
func TestReplaceHidesEachValueInARandomText(t *testing.T) {
	t.Parallel()

	const (
		rounds    = 50_000
		maxValues = 5
		maxValue  = 8
		maxText   = 40
	)

	below := numbersBelow(t)
	word := func(n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = "xy"[below(2)]
		}

		return string(b)
	}

	for range rounds {
		values := make([]string, 1+below(maxValues))
		for i := range values {
			values[i] = word(1 + below(maxValue))
		}

		text := word(below(maxText))
		if got, want := textmask.Replace(text, mark, values), model(text, values); got != want {
			t.Fatalf("Replace(%q, %q) = %q, want %q", text, values, got, want)
		}
	}
}

// longCases are texts in which a value overlaps itself at many places, or in which many
// copies of one value occur.
func longCases() map[string]struct {
	text   string
	values []string
	want   string
} {
	const size = 64 << 10

	return map[string]struct {
		text   string
		values []string
		want   string
	}{
		"one letter": {
			strings.Repeat("a", size) + "b", []string{strings.Repeat("a", size/4)}, mark + "b",
		},
		"a period of seven": {
			"c" + strings.Repeat("aaaaaab", size), []string{strings.Repeat("aaaaaab", size/4)}, "c" + mark,
		},
		"many copies of a short value": {
			strings.Repeat("x1", size/2), slices.Repeat([]string{"x"}, 1000), strings.Repeat(mark+"1", size/2),
		},
	}
}

func TestReplaceInALongText(t *testing.T) {
	t.Parallel()

	for name, tc := range longCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if got := textmask.Replace(tc.text, mark, tc.values); got != tc.want {
				t.Errorf("Replace gives %d bytes, want %d other bytes", len(got), len(tc.want))
			}
		})
	}
}

// BenchmarkReplace shows the time and the memory for the texts of longCases.
func BenchmarkReplace(b *testing.B) {
	for name, tc := range longCases() {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()

			for b.Loop() {
				textmask.Replace(tc.text, mark, tc.values)
			}
		})
	}
}

// numbersBelow returns a function that gives a number from 0 to n-1, for n up to 256.
// The seed is fixed.
func numbersBelow(t *testing.T) func(n int) int {
	t.Helper()

	src := rand.NewChaCha8([32]byte{1})

	return func(n int) int {
		var b [1]byte
		if _, err := src.Read(b[:]); err != nil {
			t.Fatalf("read a random byte: %v", err)
		}

		return int(b[0]) % n
	}
}

// model returns text as Replace must give it. It looks for each value at each byte.
func model(text string, values []string) string {
	var out strings.Builder

	end := 0

	for i := range len(text) {
		length := 0

		for _, value := range values {
			if strings.HasPrefix(text[i:], value) {
				length = max(length, len(value))
			}
		}

		if length > 0 && i >= end {
			out.WriteString(mark)
		}

		end = max(end, i+length)
		if i >= end {
			out.WriteByte(text[i])
		}
	}

	return out.String()
}
