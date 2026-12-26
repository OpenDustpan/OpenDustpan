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

// TestEachCommandPrintsTheDeclaredDefaults proves that each command sets the
// usage function that prints the declared defaults. The flag package has a
// usage function of its own, which prints the default of the registration, so
// a command that sets none still prints its flags. A bool flag always
// registers false. The test declares another default, which only PrintUsage
// and PrintDefaults show.
//
// The test changes the declarations, so it does not run in parallel.
func TestEachCommandPrintsTheDeclaredDefaults(t *testing.T) {
	t.Chdir(t.TempDir())

	for _, command := range commandTable() {
		for _, s := range command.Settings {
			if s.Kind == cli.KindBool {
				declared := s.Default
				s.Default = "1"

				t.Cleanup(func() { s.Default = declared })
			}
		}
	}

	// These commands have no bool flag, so this test cannot see their usage
	// function.
	noBool := []string{"health", "key generate"}

	for _, command := range commandTable() {
		path := strings.Join(command.Path, " ")
		hasFlag := slices.ContainsFunc(command.Settings, func(s *cli.Setting) bool { return s.Flag != "" })
		hasBool := slices.ContainsFunc(command.Settings, func(s *cli.Setting) bool {
			return s.Flag != "" && s.Kind == cli.KindBool
		})

		if hasFlag && hasBool == slices.Contains(noBool, path) {
			t.Errorf("%s has a bool flag = %v, but the list of this test says otherwise", path, hasBool)
		}

		if hasBool && !strings.Contains(outputOf(t, slices.Concat(command.Path, []string{"-h"})), "(default 1)") {
			t.Errorf("%s -h does not print the declared defaults", path)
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
