package server

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/backup"
)

// TestRestoreAnswerReportsHeldUnits checks the detail answer and keeps the
// IDs out of the list. A damaged report must not supply arbitrary text.
func TestRestoreAnswerReportsHeldUnits(t *testing.T) {
	t.Parallel()
	var row backup.RestoreRecord
	var report backup.DevStripReport
	row.DevReport = &report
	for _, tc := range []struct {
		name    string
		ids     []string
		more    bool
		corrupt bool
	}{
		{name: "none", ids: nil, more: false, corrupt: false},
		{name: "held", ids: []string{"stk-1", "ws-2"}, more: false, corrupt: false},
		{name: "truncated", ids: slices.Repeat([]string{"ws-1"}, backup.MaxHeldUnits), more: true, corrupt: false},
		{name: "untrusted", ids: []string{"unsafe\nvalue"}, more: false, corrupt: true},
		{name: "overflow", ids: slices.Repeat([]string{"ws-1"}, backup.MaxHeldUnits+1), more: false, corrupt: true},
		{name: "missing IDs", ids: nil, more: true, corrupt: true},
	} {
		report.HeldUnits, report.MoreHeldUnits = tc.ids, tc.more
		doc, err := restoreAnswerOf(row)
		if tc.corrupt {
			if !errors.Is(err, backup.ErrCorrupt) {
				t.Errorf("%s: got %v, want a corrupt report", tc.name, err)
			}
			continue
		}
		if err != nil || !slices.Equal(doc.HeldUnits, tc.ids) || doc.MoreHeldUnits != tc.more {
			t.Errorf("%s: held units = %q, more = %t, error = %v", tc.name, doc.HeldUnits, doc.MoreHeldUnits, err)
		}
		body, err := json.Marshal(doc)
		if err != nil || strings.Contains(string(body), `"heldUnits"`) != (len(tc.ids) > 0) ||
			strings.Contains(string(body), `"moreHeldUnits":true`) != tc.more {
			t.Errorf("%s: detail = %s, error = %v", tc.name, body, err)
		}
		summary, err := json.Marshal(summarizeRestore(row))
		if err != nil || strings.Contains(string(summary), "ws-") {
			t.Errorf("%s: summary = %s, error = %v", tc.name, summary, err)
		}
	}
}
