package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
)

// badBoolValue is a value that no bool variable accepts.
const badBoolValue = "maybe"

// commandBool is one bool variable that one command declares.
type commandBool struct {
	cmd      cli.Command
	variable string
}

// commandBools answers each bool variable of each command of the binary.
func commandBools() []commandBool {
	var out []commandBool

	for _, cmd := range commandTable() {
		for _, setting := range cmd.Settings {
			if setting.Kind == cli.KindBool && setting.Env != "" {
				out = append(out, commandBool{cmd: cmd, variable: setting.Env})
			}
		}
	}

	return out
}

// TestEveryCommandRefusesBadBoolVariable proves that each command of the
// binary refuses each bool variable that its settings declare when the
// variable holds a value that is not a bool. The command stops before it
// parses its flags, so --help shows that it does no other work: a command
// that read the variable as false would stop with flag.ErrHelp instead. The
// context is canceled too, so a command that went on would stop at once.
//
// host create-temp-admin reads DUSTPAN_DISABLE_HOST_RECOVERY after its flags,
// with the injected lookup, and refuses the value before it opens the store.
// For that variable the command runs with no argument, so the read is reached.
func TestEveryCommandRefusesBadBoolVariable(t *testing.T) {
	readAfterFlags := map[string]bool{"DUSTPAN_DISABLE_HOST_RECOVERY": true}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	bools := commandBools()

	// Each bool variable starts empty, so only the variable of a subtest holds
	// a bad value.
	for _, b := range bools {
		t.Setenv(b.variable, "")
	}

	// The table must hold the commands that the check is for: the client
	// commands with --allow-tls12, host create-temp-admin and serve.
	if len(bools) < 10 {
		t.Fatalf("found %d bool variables, want the bool variables of every command", len(bools))
	}

	for _, b := range bools {
		t.Run(strings.Join(b.cmd.Path, " ")+" "+b.variable, func(t *testing.T) {
			t.Setenv(b.variable, badBoolValue)

			args := []string{"--help"}
			if readAfterFlags[b.variable] {
				args = nil
			}

			err := b.cmd.Run(ctx, args, io.Discard, io.Discard)
			if !errors.Is(err, cli.ErrBadBool) {
				t.Fatalf("%s=%s: error = %v, want ErrBadBool", b.variable, badBoolValue, err)
			}

			if !strings.Contains(err.Error(), b.variable) || strings.Contains(err.Error(), badBoolValue) {
				t.Fatalf("error %q must name %s and not the value", err, b.variable)
			}
		})
	}
}
