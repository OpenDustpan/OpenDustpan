package launcher_test

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/launcher"
)

// overlapCases are secrets that share bytes in a text. No byte of a place where a
// secret occurs may stay.
func overlapCases() map[string]struct {
	secrets []string
	text    string
	want    string
} {
	return map[string]struct {
		secrets []string
		text    string
		want    string
	}{
		"one starts with another": {
			[]string{"admin", "admin-x9"}, "a admin-x9 b admin c admin-x", "a [masked] b [masked] c [masked]-x",
		},
		"three in a chain": {
			[]string{
				"abcd",
				"abcdef",
				"abcdefgh",
			},
			"abcdefgh abcdefg abcde abcd",
			"[masked] [masked]g [masked]e [masked]",
		},
		"one in the middle of another": {
			[]string{"cdef", "abcdefgh"}, "abcdefgh abcdefg cdef", "[masked] ab[masked]g [masked]",
		},
		"the end of one is the start of the next": {
			[]string{"abcd", "cdef"}, "abcdef abcd cdef", "[masked] [masked] [masked]",
		},
		"three overlap in a row": {
			[]string{"abcd", "defg", "ghij"}, "xabcdefghijx", "x[masked]x",
		},
		"one overlaps itself": {[]string{"abab"}, "ababab ab", "[masked] ab"},
		"one after another":   {[]string{"abcd", "efgh"}, "abcdefgh", "[masked][masked]"},
		"a longer one does not complete": {
			[]string{"abcd", "bcdefgh"}, "abcdefg", "[masked]efg",
		},
	}
}

// TestMaskerHidesSecretsThatOverlap writes each text whole, in two parts at each
// byte, and one byte at a time. The result is the same each time.
//
// Removal test: call matchAt before couldStart, or skip the bytes of a match.
func TestMaskerHidesSecretsThatOverlap(t *testing.T) {
	t.Parallel()

	for name, tc := range overlapCases() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			splits := [][]string{{tc.text}, strings.Split(tc.text, "")}
			for i := 1; i < len(tc.text); i++ {
				splits = append(splits, []string{tc.text[:i], tc.text[i:]})
			}

			for _, parts := range splits {
				if got := maskAll(t, tc.secrets, parts...); got != tc.want {
					t.Errorf("parts %q: masked = %q, want %q", parts, got, tc.want)
				}
			}

			reversed := slices.Clone(tc.secrets)
			slices.Reverse(reversed)

			if got := maskAll(t, reversed, tc.text); got != tc.want {
				t.Errorf("secrets %q: masked = %q, want %q", reversed, got, tc.want)
			}
		})
	}
}

// TestMaskerHidesEachSecretInARandomText compares the masker with a simple model
// for random secrets of two letters, so that they overlap often, and random splits.
// The seed is fixed, so a failure occurs again.
func TestMaskerHidesEachSecretInARandomText(t *testing.T) {
	t.Parallel()

	const (
		rounds     = 50_000
		maxSecrets = 5
		moreLen    = 5
		maxText    = 40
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
		secrets := make([]string, 1+below(maxSecrets))
		for i := range secrets {
			secrets[i] = word(launcher.MinMaskLen + below(moreLen))
		}

		text := word(below(maxText))

		var parts []string
		for rest := text; rest != ""; {
			n := 1 + below(len(rest))
			parts, rest = append(parts, rest[:n]), rest[n:]
		}

		got := maskAll(t, secrets, parts...)
		if want := maskModel(secrets, text); got != want {
			t.Fatalf("secrets %q, parts %q: masked = %q, want %q", secrets, parts, got, want)
		}

		for _, secret := range secrets {
			if strings.Contains(got, secret) {
				t.Fatalf("secrets %q, parts %q: %q holds %q", secrets, parts, got, secret)
			}
		}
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

// maskModel returns text as the masker must give it. It marks each byte of each
// place where a secret occurs. A place that starts after the end of all places
// before it gives a new mask.
func maskModel(secrets []string, text string) string {
	var out strings.Builder

	end := 0

	for i := range len(text) {
		length := 0

		for _, secret := range secrets {
			if strings.HasPrefix(text[i:], secret) {
				length = max(length, len(secret))
			}
		}

		if length > 0 && i >= end {
			out.WriteString(launcher.MaskText)
		}

		end = max(end, i+length)
		if i >= end {
			out.WriteByte(text[i])
		}
	}

	return out.String()
}
