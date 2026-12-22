package main

import (
	"bytes"
	"flag"
	"io"
	"slices"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
)

// usageCanary is a value that no output may show.
const usageCanary = "canary-7f3a"

// usageArgs are the ways to an error of the command line: a request for help, a
// flag with a typing error, a value that does not parse, and a wrong number of
// arguments. No command accepts any of them, so no command does its work.
func usageArgs() [][]string {
	return [][]string{
		{"-h"},
		{"--databse", "x"},
		{"--allow-tls12=maybe"},
		{"one", "two", "three", "four"},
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

// checkNoCanary runs the command with each wrong command line and fails when
// an output holds the canary.
func checkNoCanary(t *testing.T, command *cli.Command) {
	t.Helper()

	for _, args := range usageArgs() {
		line := slices.Concat(command.Path, args)
		if strings.Contains(outputOf(t, line), usageCanary) {
			t.Errorf("run %v shows the value of a variable", line)
		}
	}
}

// TestNoCommandLineErrorShowsAVariable puts a canary in one variable of a
// command at a time. A container keeps this output in its log, and a variable
// can hold a password.
func TestNoCommandLineErrorShowsAVariable(t *testing.T) {
	t.Chdir(t.TempDir())

	for _, command := range commandTable() {
		for _, s := range command.Settings {
			if s.Env == "" {
				continue
			}

			t.Run(strings.Join(command.Path, " ")+" "+s.Env, func(t *testing.T) {
				t.Setenv(s.Env, usageCanary)
				checkNoCanary(t, &command)
			})
		}
	}
}

// TestNoCommandLineErrorShowsAnyVariable puts a canary in all variables at
// once, also in those that a command does not declare. The bool variables stay
// unset, because a command stops at the first bad bool.
func TestNoCommandLineErrorShowsAnyVariable(t *testing.T) {
	t.Chdir(t.TempDir())

	for _, name := range append(cli.DeclaredEnvs(), cli.ExternalSecretEnvs()...) {
		if s := cli.ByEnv(name); s == nil || s.Default != "false" {
			t.Setenv(name, usageCanary)
		}
	}

	for _, command := range commandTable() {
		checkNoCanary(t, &command)
	}
}

// TestEachCommandWithFlagsPrintsThem proves that the walk above reaches the
// usage text: each command that declares a flag prints it.
func TestEachCommandWithFlagsPrintsThem(t *testing.T) {
	t.Parallel()

	for _, command := range commandTable() {
		for _, s := range command.Settings {
			// The off switch of the host command has a variable and no flag.
			if s.Flag == "" || s.Flag == "disable-host-recovery" {
				continue
			}

			for _, arg := range []string{"-h", "--databse"} {
				line := slices.Concat(command.Path, []string{arg})
				if !strings.Contains(outputOf(t, line), "  -"+s.Flag) {
					t.Errorf("run %v does not print the flag -%s", line, s.Flag)
				}
			}
		}
	}
}

// TestEachUsageFunctionHidesAValue gives each usage function a flag that
// another registration gave the value of its variable as its default.
func TestEachUsageFunctionHidesAValue(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		setUsage func(*flag.FlagSet, io.Writer)
		flag     string
	}{
		"serve": {setServeUsage, "database"},
		"dev":   {setDevUsage, "listen"},
		"host":  {func(fs *flag.FlagSet, _ io.Writer) { setHostUsage(fs) }, "database"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer

			fs := flag.NewFlagSet(name, flag.ContinueOnError)
			fs.SetOutput(&out)
			fs.String(tc.flag, usageCanary, "a setting")
			tc.setUsage(fs, &out)
			fs.Usage()

			if got := out.String(); strings.Contains(got, usageCanary) ||
				!strings.Contains(got, "  -"+tc.flag+" string") {
				t.Errorf("usage text = %q, want the flag with no value", got)
			}
		})
	}
}

// TestHelpOfServeAndDev proves that the two commands use their own usage
// functions, and that dev shows its own default for the listen address.
func TestHelpOfServeAndDev(t *testing.T) {
	t.Parallel()

	for command, want := range map[string][]string{
		"serve": {"Variables that hold a secret", `(default ":8080")`},
		"dev":   {"dev reads only these variables", `(default "127.0.0.1:8080")`},
	} {
		got := outputOf(t, []string{command, "-h"})
		for _, text := range want {
			if !strings.Contains(got, text) {
				t.Errorf("%s -h does not show %q", command, text)
			}
		}
	}
}
