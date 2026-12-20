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

		if err := newTestFlagSet(t, &f).Parse(args); err != nil {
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

// TestServeRefusesAPasswordHashBudgetFromEachSource resolves a hostile
// budget from the variable and from the configuration file as serve does,
// and runs the start check of serve. The check refuses each value with the
// error that names the flag, so a value out of range has no path into the
// server through a source that is not the flag. It fails when the check is
// removed.
func TestServeRefusesAPasswordHashBudgetFromEachSource(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"65535", "0", "-1", "4294967296"} {
		f := parseServeFlags(t, map[string]string{"DUSTPAN_PASSWORD_HASH_MEMORY_BUDGET_KIB": value})
		if err := f.check(); !errors.Is(err, errHashBudget) {
			t.Errorf("check with the variable %q = %v, want errHashBudget", value, err)
		}
	}

	// The file refuses a negative number by its type before the check, so
	// only the variable sends one.
	for _, value := range []string{"65535", "0", "4294967296"} {
		config := writeConfig(t, "password.hashMemoryBudgetKiB: "+value+"\n")

		f := parseServeFlags(t, nil, "--config", config)
		if err := f.check(); !errors.Is(err, errHashBudget) {
			t.Errorf("check with the file key %q = %v, want errHashBudget", value, err)
		}
	}
}
