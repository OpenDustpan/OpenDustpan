package runner_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/runner"
)

// TestCheckReleaseReason proves the allowlist of the reason of a release: each
// hostile reason returns ErrInvalid, and the error never holds the reason.
func TestCheckReleaseReason(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		reason string
		ok     bool
	}{
		{"empty", "", true},
		{"plain text", "canceled", true},
		{"text with spaces", "ImagePullBackOff: image not found", true},
		{"non-ASCII letters", "Abbruch durch Bediener: Größe", true},
		{"at the limit", strings.Repeat("a", runner.MaxReleaseReasonBytes), true},
		{"one byte over the limit", strings.Repeat("a", runner.MaxReleaseReasonBytes+1), false},
		{"CR", "canceled\rfake", false},
		{"LF", "canceled\nlevel=ERROR msg=fake", false},
		{"CR LF", "step-user-refused\r\nx", false},
		{"tab", "a\tb", false},
		{"NUL", "a\x00b", false},
		{"escape", "a\x1b[31mred", false},
		{"DEL", "a\x7fb", false},
		{"right-to-left override", "a\u202eb", false},
		{"zero width space", "a\u200bb", false},
		{"line separator", "a\u2028b", false},
		{"invalid UTF-8", "a\xffb", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := runner.CheckReleaseReason(tc.reason)
			if tc.ok != (err == nil) {
				t.Fatalf("CheckReleaseReason(%q) = %v, want ok %v", tc.reason, err, tc.ok)
			}

			if err != nil && !errors.Is(err, runner.ErrInvalid) {
				t.Fatalf("error = %v, want ErrInvalid", err)
			}

			if err != nil && tc.reason != "" && strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("error %q holds the reason", err)
			}
		})
	}
}

// TestSafeReleaseReason proves that the text of a record never holds a rune
// that is not printable or more than the limit, also for a reason that no
// check refused.
func TestSafeReleaseReason(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("ä", runner.MaxReleaseReasonBytes) // two bytes each

	tests := []struct {
		name   string
		reason string
		want   string
	}{
		{"plain text", "canceled", "canceled"},
		{"CR and LF", "canceled\r\nlevel=ERROR msg=fake", "canceledlevel=ERROR msg=fake"},
		{"control and format runes", "a\x00\x1b\u202e\u200bb\t", "ab"},
		{"invalid UTF-8", "a\xffb", "ab"},
		{"over the limit, cut on a rune boundary", long, strings.Repeat("ä", runner.MaxReleaseReasonBytes/2)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := runner.SafeReleaseReason(tc.reason)
			if got != tc.want {
				t.Fatalf("SafeReleaseReason(%q) = %q, want %q", tc.reason, got, tc.want)
			}

			if runner.CheckReleaseReason(got) != nil {
				t.Fatalf("SafeReleaseReason(%q) = %q, which the check refuses", tc.reason, got)
			}
		})
	}
}
