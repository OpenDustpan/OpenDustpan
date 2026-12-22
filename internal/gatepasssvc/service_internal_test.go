package gatepasssvc

import (
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/audit"
)

// TestEntryTextIsOneSafeLine sends hostile reasons straight to the step that
// writes a reason into an audit entry, as if the checks of the handler and of
// the pass had failed.
func TestEntryTextIsOneSafeLine(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ in, want string }{
		"plain text":      {"incident 42: é", "incident 42: é"},
		"a line break":    {"ok\r\noutcome=allowed", "ok  outcome=allowed"},
		"NUL":             {"a\x00b", "a b"},
		"escape":          {"a\x1b[31mb", "a [31mb"},
		"bidi override":   {"a\u202eb", "a b"},
		"zero width":      {"a\u200bb", "a b"},
		"line separator":  {"a\u2028b", "a b"},
		"invalid UTF-8":   {"a\xffb", "a b"},
		"over the length": {strings.Repeat("é", audit.MaxReasonLen+1), strings.Repeat("é", audit.MaxReasonLen)},
	} {
		if got := entryText(tc.in); got != tc.want {
			t.Errorf("%s: entryText = %q, want %q", name, got, tc.want)
		}
	}
}
