package consolesignin_test

import (
	"testing"

	"opendustpan.org/opendustpan/internal/consolesignin"
)

// TestCondition checks On and Off for each known value and for hostile
// values: an empty, an unknown and a value in another case are neither on
// nor a known cause.
func TestCondition(t *testing.T) {
	t.Parallel()

	cases := []struct {
		c       consolesignin.Condition
		on, off bool
	}{
		{consolesignin.Provider, true, false},
		{consolesignin.Dev, true, false},
		{consolesignin.Stored, true, false},
		{consolesignin.NoProviders, false, true},
		{consolesignin.NoSessions, false, true},
		{consolesignin.NoPublicURL, false, true},
		{consolesignin.PublicURLNotUsable, false, true},
		{"", false, false},
		{"unknown", false, false},
		{"PROVIDER", false, false},
		{"provider ", false, false},
	}

	for _, tc := range cases {
		if got := tc.c.On(); got != tc.on {
			t.Errorf("%q.On() = %t, want %t", tc.c, got, tc.on)
		}

		if got := tc.c.Off(); got != tc.off {
			t.Errorf("%q.Off() = %t, want %t", tc.c, got, tc.off)
		}
	}
}
