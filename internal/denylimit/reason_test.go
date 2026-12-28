package denylimit_test

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/denylimit"
	"opendustpan.org/opendustpan/pkg/audit"
)

// TestPendingReasonHoldsHostileText proves that the text of a client or a network
// never makes a reason that the audit store refuses, which would lose the count.
func TestPendingReasonHoldsHostileText(t *testing.T) {
	t.Parallel()

	for name, text := range map[string]string{
		"a line break":    "192.0.2.1\r\nforged",
		"a direction":     "192.0.2.1\u202eforged",
		"not valid UTF-8": "192.0.2.1\xff",
		"a long text":     strings.Repeat("ü", 2*audit.MaxReasonLen),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var pending denylimit.Pending

			pending.Suppressed, pending.Network, pending.First = 7, text, text

			got := pending.Reason()
			if err := audit.ValidateReason(got); err != nil {
				t.Fatalf("reason %q = %v, want a valid reason", got, err)
			}

			if !strings.HasPrefix(got, "7 further refusals") || !strings.HasSuffix(got, "any channel") {
				t.Fatalf("reason = %q, want the count and the note on the channel", got)
			}
		})
	}
}
