package job

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/quick"
)

// subsOf returns one substitution for each text of matches.
func subsOf(matches ...string) []Substitution {
	subs := make([]Substitution, 0, len(matches))
	for _, m := range matches {
		subs = append(subs, Substitution{Match: []byte(m)})
	}

	return subs
}

// TestSubstituteReplacesOverlaps checks the text and the count for matches that
// overlap, touch or are the marker.
func TestSubstituteReplacesOverlaps(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", MaxSubstitutionBytes)

	cases := []struct {
		name    string
		text    string
		matches []string
		want    string
		count   int
	}{
		{"two matches overlap", "k=abcdef;", []string{"abc", "cdef"}, "k=[redacted];", 1},
		{"the other order", "k=abcdef;", []string{"cdef", "abc"}, "k=[redacted];", 1},
		{"a match overlaps itself", "k=aXaXa;", []string{"aXa"}, "k=[redacted];", 1},
		{"a chain of three", "k=abcdefg;", []string{"abc", "cde", "efg"}, "k=[redacted];", 1},
		{"a match inside a longer one", "k=abcdef;", []string{"abcdef", "cd"}, "k=[redacted];", 1},
		{"a longer match starts inside", "k=abcdefgh;", []string{"abcd", "bc", "defgh"}, "k=[redacted];", 1},
		{"matches that touch", "k=abcdef;", []string{"abc", "def"}, "k=[redacted][redacted];", 2},
		{"the end of the text", "abcd", []string{"abc", "cd"}, "[redacted]", 1},
		{"longer than the longest match", "k=" + long + long + "a;", []string{long}, "k=[redacted];", 1},
		{"the marker", "k=[redacted];", []string{RedactMarker}, "k=[redacted];", 1},
		{"two markers", "k=[redacted][redacted];", []string{RedactMarker}, "k=[redacted][redacted];", 2},
		{"the marker next to a match", "k=[redacted]abc;", []string{RedactMarker, "abc"}, "k=[redacted][redacted];", 2},
		{"a match over a part of the marker", "k=[redacted]abc;", []string{RedactMarker, "]abc"}, "k=[redacted];", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, count, err := substitute(t.Context(), []byte(tc.text), subsOf(tc.matches...))
			if err != nil || string(got) != tc.want || count != tc.count {
				t.Errorf("substitute = %q, %d, %v, want %q, %d", clip(string(got)), count, err, tc.want, tc.count)
			}
		})
	}
}

// slowSubstitute is a simple reference for substitute. It marks each byte of
// each match, and each start of a match that no earlier match covers. It
// returns the positions of the matches that are not in text.
func slowSubstitute(text string, matches []string) (string, int, []int) {
	covered := make([]bool, len(text))
	inside := make([]bool, len(text)) // inside is true for a byte that a match joins to the byte before it.

	var missing []int

	for k, m := range matches {
		seen := false

		for i := 0; i+len(m) <= len(text); i++ {
			if text[i:i+len(m)] != m {
				continue
			}

			seen = true

			for b := i; b < i+len(m); b++ {
				covered[b] = true
				inside[b] = inside[b] || b > i
			}
		}

		if !seen {
			missing = append(missing, k+1)
		}
	}

	var out strings.Builder

	count := 0

	for i := range len(text) {
		switch {
		case !covered[i]:
			out.WriteByte(text[i])
		case !inside[i]:
			out.WriteString(RedactMarker)

			count++
		default:
			// The marker before this byte replaces it.
		}
	}

	return out.String(), count, missing
}

// wordOf returns a text of 1 to most letters of a small alphabet, which bits
// chooses. Texts of three letters overlap often.
func wordOf(bits, most uint64) string {
	n := 1 + bits%most
	bits /= most

	b := make([]byte, 0, n)
	for range n {
		b = append(b, "abc"[bits%3])
		bits /= 3
	}

	return string(b)
}

// TestSubstituteEqualsTheReference compares substitute with slowSubstitute on
// many small random texts, with one to four matches.
func TestSubstituteEqualsTheReference(t *testing.T) {
	t.Parallel()

	const rounds = 50_000

	replaced := 0

	same := func(textBits uint64, matchBits [4]uint64, count uint8) bool {
		text := wordOf(textBits, 16)

		matches := make([]string, 0, len(matchBits))
		for _, bits := range matchBits[:1+count%4] {
			matches = append(matches, wordOf(bits, 5))
		}

		want, wantCount, missing := slowSubstitute(text, matches)
		got, gotCount, err := substitute(t.Context(), []byte(text), subsOf(matches...))

		if len(missing) > 0 {
			unmatched, ok := errors.AsType[*UnmatchedError](err)
			if !ok || !slices.Equal(unmatched.Positions, missing) {
				t.Errorf("substitute(%q, %q) = %v, want the positions %v", text, matches, err, missing)
			}

			return ok
		}

		replaced++

		if err != nil || string(got) != want || gotCount != wantCount {
			t.Errorf("substitute(%q, %q) = %q, %d, %v, want %q, %d", text, matches, got, gotCount, err, want, wantCount)

			return false
		}

		return true
	}

	if err := quick.Check(same, &quick.Config{MaxCount: rounds, MaxCountScale: 0, Rand: nil, Values: nil}); err != nil {
		t.Error(err)
	}

	if replaced < rounds/20 {
		t.Errorf("%d of %d rounds replaced a text, want at least %d", replaced, rounds, rounds/20)
	}
}
