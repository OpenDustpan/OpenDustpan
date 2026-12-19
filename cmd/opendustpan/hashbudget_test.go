package main

import (
	"errors"
	"testing"
)

// TestServeChecksThePasswordHashBudget sends each hostile value of
// --password-hash-memory-budget-kib to the start check of serve. A value
// below 64 MiB, a negative value and a value over the largest uint32 are
// refused with the error that names the flag. The default and the bounds
// pass, and the check keeps the value for the server. It fails when the check
// is removed.
func TestServeChecksThePasswordHashBudget(t *testing.T) {
	t.Parallel()

	cases := []struct {
		value string
		want  uint32
		ok    bool
	}{
		{"", 81920, true},
		{"65536", 65536, true},
		{"4294967295", 4294967295, true},
		{"65535", 0, false},
		{"0", 0, false},
		{"-1", 0, false},
		{"-9223372036854775808", 0, false},
		{"4294967296", 0, false},
		{"9223372036854775807", 0, false},
	}

	for _, tc := range cases {
		var f serveFlags

		args := []string{}
		if tc.value != "" {
			args = append(args, "--password-hash-memory-budget-kib="+tc.value)
		}

		if err := newTestFlagSet(&f).Parse(args); err != nil {
			t.Fatalf("parse %q: %v", tc.value, err)
		}

		err := f.check()
		if !tc.ok {
			if !errors.Is(err, errHashBudget) {
				t.Errorf("check with %q = %v, want errHashBudget", tc.value, err)
			}

			continue
		}

		if err != nil || f.passwordHashBudget != tc.want {
			t.Errorf("check with %q = %v, budget %d, want nil and %d", tc.value, err, f.passwordHashBudget, tc.want)
		}
	}
}
