package unmanaged_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/unmanaged"
)

// TestValidTargetID proves the form of the stable ID of a sweep target: the
// prefix, then at least one allowed character, within the length bound.
func TestValidTargetID(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		id   string
		want bool
	}{
		{"utg-abc123", true},
		{"", false},
		{"utg-", false},
		{"abc123", false},
		{"UTG-abc", false},
		{"utg-a b", false},
		{"utg-a\nb", false},
		{"utg-a'b", false},
		{"utg-" + strings.Repeat("a", 60), true},
		{"utg-" + strings.Repeat("a", 61), false},
	} {
		if got := unmanaged.ValidTargetID(tc.id); got != tc.want {
			t.Errorf("ValidTargetID(%q) = %v, want %v", tc.id, got, tc.want)
		}
	}
}
