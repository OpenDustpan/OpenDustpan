//go:build e2e

package e2e

import "testing"

// TestMaskAll checks that no secret stays in the output of a masked step, and
// that the rest of the output stays readable.
func TestMaskAll(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		output  string
		want    string
		secrets []string
	}{
		{"each place", "a tok b tok", "a [redacted] b [redacted]", []string{"tok"}},
		{"each secret", "one two three", "[redacted] [redacted] three", []string{"one", "two"}},
		{"a secret that starts with another", "x abcdef y", "x [redacted] y", []string{"abc", "abcdef"}},
		{"secrets that overlap", "x abcd y", "x [redacted] y", []string{"abc", "bcd"}},
		{"no secret in the output", "error: refused", "error: refused", []string{"tok"}},
		{"unknown secret", "error: refused", "[redacted]", []string{""}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := maskAll(tc.output, tc.secrets); got != tc.want {
				t.Fatalf("maskAll() = %q, want %q", got, tc.want)
			}
		})
	}
}
