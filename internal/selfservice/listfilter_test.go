package selfservice_test

import (
	"errors"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/selfservice"
)

// TestListFilterChecked proves that a filter that no request can match is a fault
// of the caller, before a store reads it.
func TestListFilterChecked(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", 129)

	for _, tc := range []struct {
		blueprint, unit string
		after           selfservice.RequestID
		ok              bool
	}{
		{"", "", "", true},
		{"postgres", "ws-0123abc", "req-0123abc", true},
		{"", long[:128], "", true},
		{"post\x00gres", "", "", false},
		{"Postgres", "", "", false},
		{"", "ws-\x00", "", false},
		{"", "ws-' OR 1=1", "", false},
		{"", long, "", false},
		{"", "", "req-\xff", false},
		{"", "", selfservice.RequestID(long), false},
	} {
		_, err := selfservice.ListFilter{
			Namespace: "payments", Blueprint: tc.blueprint, UnitID: tc.unit, States: nil, After: tc.after, Limit: 0,
		}.Checked()
		if (err == nil) != tc.ok || (err != nil && !errors.Is(err, selfservice.ErrInvalid)) {
			t.Errorf("Checked(%q, %q, %q) = %v, want ok %v", tc.blueprint, tc.unit, tc.after, err, tc.ok)
		}
	}
}
