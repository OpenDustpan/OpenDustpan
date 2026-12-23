package server

import (
	"testing"
	"time"
)

// TestDamageIsReportedOnce proves that a damaged provider is reported when it
// appears or changes, and not at each read of the providers.
func TestDamageIsReportedOnce(t *testing.T) {
	t.Parallel()

	of := func(broken string) *headerRules { return &headerRules{readAt: time.Time{}, broken: broken, rules: nil} }

	for name, tc := range map[string]struct {
		last *headerRules
		next string
		want bool
	}{
		"first read, damaged":  {nil, "iap: x", true},
		"first read, sound":    {nil, "", false},
		"the same damage":      {of("iap: x"), "iap: x", false},
		"another damage":       {of("iap: x"), "iap: y", true},
		"damage after a sound": {of(""), "iap: x", true},
		"repaired":             {of("iap: x"), "", false},
	} {
		if got := of(tc.next).newDamage(tc.last); got != tc.want {
			t.Errorf("%s: newDamage = %t, want %t", name, got, tc.want)
		}
	}
}
