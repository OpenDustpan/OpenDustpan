package firstadminsvc

import "testing"

// TestRedactHidesSecretsThatOverlap gives redact the text of an error directly, as if
// each layer above it failed.
func TestRedactHidesSecretsThatOverlap(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		secrets []string
		text    string
		want    string
	}{
		{"no secret", []string{""}, "insert failed", "insert failed"},
		{"two secrets", []string{"code-1", "digest-2"}, "args code-1, digest-2", "args [redacted], [redacted]"},
		{"one starts with an earlier one", []string{"code", "code-tail"}, "args code-tail", "args [redacted]"},
		{"the end of one is the start of the next", []string{"abcd", "cdef"}, "args abcdef", "args [redacted]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := redact(tc.text, tc.secrets); got != tc.want {
				t.Errorf("redact(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}
