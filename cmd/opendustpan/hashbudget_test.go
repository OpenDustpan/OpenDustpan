package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// TestServeRefusesAPasswordHashBudgetFromEachSource starts serve with a
// hostile budget from the variable and from the configuration file. serve
// stops with the error that names the flag before it opens the store, so a
// value out of range has no path into the server through a source that is
// not the flag. It fails when the check is removed.
//
//nolint:paralleltest // serve reads process environment, so this test sets it and runs its cases in order.
func TestServeRefusesAPasswordHashBudgetFromEachSource(t *testing.T) {
	database := "sqlite:" + filepath.Join(t.TempDir(), "dustpan.db")

	// The deadline ends a serve that starts by mistake, so a removed check
	// fails the test and does not stop it.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	for _, value := range []string{"65535", "0", "-1", "4294967296"} {
		setServeEnv(t, testKeyBase64())
		t.Setenv("DUSTPAN_PASSWORD_HASH_MEMORY_BUDGET_KIB", value)

		err := serve(ctx, []string{"--database", database, "--listen", "127.0.0.1:0"}, os.Stderr)
		if !errors.Is(err, errHashBudget) {
			t.Errorf("serve with the variable %q = %v, want errHashBudget", value, err)
		}

		if err := os.Unsetenv("DUSTPAN_PASSWORD_HASH_MEMORY_BUDGET_KIB"); err != nil {
			t.Fatalf("unset the variable: %v", err)
		}

		// The file refuses a negative number by its type before the check.
		if strings.HasPrefix(value, "-") {
			continue
		}

		// serve takes the key from the environment, so each start sets it again.
		setServeEnv(t, testKeyBase64())

		config := writeConfig(t, "password.hashMemoryBudgetKiB: "+value+"\n")

		err = serve(ctx, []string{"--config", config, "--database", database, "--listen", "127.0.0.1:0"},
			os.Stderr)
		if !errors.Is(err, errHashBudget) {
			t.Errorf("serve with the file key %q = %v, want errHashBudget", value, err)
		}
	}
}
