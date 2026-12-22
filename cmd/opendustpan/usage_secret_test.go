package main

import (
	"bytes"
	"flag"
	"io"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
)

// usageRuns are the commands that print the usage text of a set of settings:
// a request for help, and a flag with a typing error.
func usageRuns() [][]string {
	return [][]string{
		{"serve", "-h"},
		{"serve", "--databse", "x"},
		{"dev", "-h"},
		{"dev", "--databse", "x"},
		{"host", "create-temp-admin", "-h"},
		{"host", "create-temp-admin", "--databse", "x"},
	}
}

// outputOf returns all that a command writes, and the text of its error.
func outputOf(t *testing.T, args []string) string {
	t.Helper()

	var stdout, stderr bytes.Buffer

	err := run(t.Context(), args, &stdout, &stderr)

	out := stdout.String() + stderr.String()
	if err != nil {
		out += err.Error()
	}

	return out
}

// TestUsageTextShowsNoValueOfAVariable puts a canary in one variable at a time.
// A container keeps the usage text in its log, and a variable can hold a
// password.
func TestUsageTextShowsNoValueOfAVariable(t *testing.T) {
	const canary = "canary-7f3a"

	for _, name := range cli.DeclaredEnvs() {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, canary)

			for _, args := range usageRuns() {
				if strings.Contains(outputOf(t, args), canary) {
					t.Errorf("run %v shows the value of the variable", args)
				}
			}
		})
	}
}

// TestUsageTextNamesTheDatabaseFlag proves that the runs above print the usage
// text.
func TestUsageTextNamesTheDatabaseFlag(t *testing.T) {
	t.Parallel()

	for _, args := range usageRuns() {
		if args[0] != "dev" && !strings.Contains(outputOf(t, args), "  -database string") {
			t.Errorf("run %v does not print the flag -database", args)
		}
	}
}

// TestEachUsageFunctionHidesAValue gives each usage function a flag that
// another registration gave the value of its variable as its default.
func TestEachUsageFunctionHidesAValue(t *testing.T) {
	t.Parallel()

	const canary = "canary-7f3a"

	for name, setUsage := range map[string]func(*flag.FlagSet, io.Writer){
		"serve": setServeUsage, "dev": setDevUsage, "host": setHostUsage,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			fs := flag.NewFlagSet(name, flag.ContinueOnError)
			fs.SetOutput(&out)
			fs.String("database", canary, "the database URL")
			setUsage(fs, &out)
			fs.Usage()

			if got := out.String(); strings.Contains(got, canary) || !strings.Contains(got, "  -database string") {
				t.Errorf("usage text = %q, want the flag with no value", got)
			}
		})
	}
}
