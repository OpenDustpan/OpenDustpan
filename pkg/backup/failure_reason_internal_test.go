package backup

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

func TestFailureReason(t *testing.T) {
	t.Parallel()

	id := RestoreID("rst-failurereason")

	tests := []struct {
		name  string
		cause string
		want  string
	}{
		{name: "an empty cause", cause: "", want: ""},
		{name: "a valid cause", cause: "backup is corrupt", want: "backup is corrupt"},
		{
			name:  "a cause longer than the limit",
			cause: strings.Repeat("a", audit.MaxReasonLen+1),
			want:  "The error text is too long or not valid for the audit log. Read restore rst-failurereason.",
		},
		{
			name:  "a cause with a line break",
			cause: "line one\nline two",
			want:  "The error text is too long or not valid for the audit log. Read restore rst-failurereason.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := failureReason(id, tt.cause)
			if got != tt.want {
				t.Fatalf("failureReason(%q) = %q, want %q", tt.cause, got, tt.want)
			}

			if err := audit.ValidateReason(got); err != nil {
				t.Fatalf("failureReason(%q) = %q, not a valid reason: %v", tt.cause, got, err)
			}
		})
	}
}
