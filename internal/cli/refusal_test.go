package cli_test

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/fakecred"
)

// errRefusal is the reason of the refusals in these tests.
const errRefusal = cli.ReasonError("set another value")

// TestRefusalText checks the exact text for each source, and proves that the
// text of the cause is not in it.
func TestRefusalText(t *testing.T) {
	t.Parallel()

	const names = "invalid --installation (DUSTPAN_INSTALLATION)"

	cause := fmt.Errorf("open %s: %w", usageCanary, os.ErrNotExist)
	setting := cli.ByFlag("installation")

	for source, want := range map[cli.Source]string{
		cli.SourceFlag:    names + ", set by the flag: set another value",
		cli.SourceEnv:     names + ", set by the variable: set another value",
		cli.SourceFile:    names + ", set by the key " + setting.File + " of the configuration file: set another value",
		cli.SourceDefault: names + ": set another value",
	} {
		err := setting.Refuse(source, errRefusal, cause)
		if err.Error() != want {
			t.Errorf("text = %q, want %q", err, want)
		}

		if !errors.Is(err, errRefusal) || !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%v does not match its reason and its cause", err)
		}
	}

	if got := setting.Refuse(cli.SourceFlag, errRefusal, nil).Item(2).Error(); !strings.HasSuffix(
		got, ": item 2: set another value",
	) {
		t.Errorf("text = %q, want the position of the item", got)
	}
}

// TestRefusalShowsTheSystemError proves that the text keeps the error of the
// operating system and drops the path.
func TestRefusalShowsTheSystemError(t *testing.T) {
	t.Parallel()

	_, cause := os.ReadFile("/none/" + usageCanary)

	got := cli.ByFlag("config").Refuse(cli.SourceFlag, errRefusal, cause).Error()
	if !strings.HasSuffix(got, "(no such file or directory)") || leak(got, usageCanary) != "" {
		t.Errorf("text = %q, want the system error and no path", got)
	}
}

// TestNameSource proves that each refusal of a tree gets its own source, and
// that a source that is known stays.
func TestNameSource(t *testing.T) {
	t.Parallel()

	first := cli.ByFlag("listen").Refuse(cli.SourceDefault, errRefusal, nil)
	second := cli.ByFlag("installation").Refuse(cli.SourceDefault, errRefusal, nil)
	known := cli.ByFlag("public-url").Refuse(cli.SourceFile, errRefusal, nil)

	err := cli.NameSource(errors.Join(first, second, known), func(s *cli.Setting) cli.Source {
		if s.Flag == "listen" {
			return cli.SourceFlag
		}

		return cli.SourceEnv
	})

	for _, want := range []string{
		"--listen (DUSTPAN_LISTEN), set by the flag", "--installation (DUSTPAN_INSTALLATION), set by the variable",
		"--public-url (DUSTPAN_PUBLIC_URL), set by the key",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want %q", err, want)
		}
	}

	if cli.NameSource(nil, nil) != nil {
		t.Error("NameSource(nil) is not nil")
	}
}

// parseSet answers a flag set with one flag of each type, and its output.
func parseSet() (*flag.FlagSet, *bytes.Buffer) {
	var out bytes.Buffer

	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	fs.SetOutput(&out)
	fs.Bool("bool", false, "a bool")
	fs.Int64("int", 1, "a number")
	fs.String("text", "", "a text")
	fs.Func("func", "a function", func(text string) error { return fmt.Errorf("%w: %s", io.ErrUnexpectedEOF, text) })

	return fs, &out
}

// TestParseHidesARefusedValue proves that no text of Parse holds the value of
// a flag, for each type of flag and each wrong form.
func TestParseHidesARefusedValue(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"bool":             {[]string{"--bool=" + usageCanary}, "invalid --bool, set by the flag"},
		"number":           {[]string{"--int", usageCanary}, "invalid --int, set by the flag"},
		"function":         {[]string{"--func", usageCanary}, "invalid --func, set by the flag"},
		"first of two":     {[]string{"--int=" + usageCanary, "--bool=" + usageCanary}, "invalid --int"},
		"three dashes":     {[]string{"---text=" + usageCanary}, "has no valid flag name"},
		"no name":          {[]string{"--=" + usageCanary}, "has no valid flag name"},
		"unknown flag":     {[]string{"--txt=" + usageCanary}, "did you mean --text"},
		"refused, unknown": {[]string{"--int=" + usageCanary, "--txt"}, "invalid --int"},
		"refused, help":    {[]string{"--int=" + usageCanary, "-h"}, "invalid --int"},
		"refused, operand": {[]string{"--int=" + usageCanary, "host"}, "invalid --int"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fs, out := parseSet()

			err := cli.Parse(fs, tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse = %v, want %q", err, tc.want)
			}

			if form := leak(err.Error()+out.String(), usageCanary); form != "" {
				t.Errorf("Parse shows %s of the value: %v\n%s", form, err, out)
			}
		})
	}
}

// TestParseKeepsTheRules proves that Parse reads each good value, a bool flag
// with no value and the operands, that help stays flag.ErrHelp with the usage
// text, and that the flags keep their own values after it.
func TestParseKeepsTheRules(t *testing.T) {
	t.Parallel()

	fs, _ := parseSet()
	if err := cli.Parse(fs, []string{"--bool", "--int", "7", "--text", "x", "one", "--two"}); err != nil {
		t.Fatalf("Parse: %v", err)
	}

	for name, want := range map[string]string{"bool": "true", "int": "7", "text": "x"} {
		if got := fs.Lookup(name).Value.String(); got != want {
			t.Errorf("--%s = %q, want %q", name, got, want)
		}
	}

	if fs.NArg() != 2 {
		t.Errorf("operands = %q, want two", fs.Args())
	}

	if err := fs.Set("int", "x"); err == nil {
		t.Error("the flag keeps the guard after Parse: a wrong value has no error")
	}

	help, out := parseSet()
	help.Usage = func() { cli.PrintUsage(help, nil) }

	err := cli.Parse(help, []string{"-h"})
	if !errors.Is(err, flag.ErrHelp) || !strings.Contains(out.String(), "-text") {
		t.Errorf("Parse -h = %v, output %q, want ErrHelp and the flags", err, out)
	}
}

// TestListenFault sends hostile addresses to the check of the form alone.
func TestListenFault(t *testing.T) {
	t.Parallel()

	for _, listen := range []string{
		"", usageCanary, "localhost", "localhost:", ":99999", ":" + usageCanary, "a b:80", "a\r\nb:80", "[" + usageCanary,
		"p@ss:80", "a/b:80", "1:2:3",
	} {
		err := cli.CheckListenForm(cli.SourceEnv, listen)
		if err == nil || leak(err.Error(), usageCanary) != "" {
			t.Errorf("CheckListenForm(%q) = %v, want a refusal with no value", listen, err)
		}
	}

	for _, listen := range []string{":0", ":65535", ":http", "127.0.0.1:80", "[::1]:80", "[fe80::1%eth0]:80", "db_1.example:80"} {
		if reason := cli.ListenFault(listen); reason != "" {
			t.Errorf("ListenFault(%q) = %q, want none", listen, reason)
		}
	}
}

// TestCheckServerHidesTheURL sends hostile server URLs to the check of the
// client commands.
func TestCheckServerHidesTheURL(t *testing.T) {
	t.Parallel()

	for _, server := range []string{
		"", usageCanary, "ftp://" + usageCanary, "https://", "https://%zz" + usageCanary,
		"https://host.example?token=" + usageCanary, "https://host.example#" + usageCanary,
		fakecred.URL("https", "app", usageCanary, "host.example", ""),
	} {
		err := cli.CheckServer(cli.SourceFlag, server)
		if err == nil || leak(err.Error(), usageCanary) != "" {
			t.Errorf("CheckServer(%q) = %v, want a refusal with no value", server, err)
		}
	}

	if err := cli.CheckServer(cli.SourceFlag, "https://host.example/base"); err != nil {
		t.Errorf("CheckServer refuses a good URL: %v", err)
	}
}

// TestDatabaseTransportRefusesAnUnclearURL proves that the check of the
// commands names the setting and its source for a URL whose parts are not
// clear, and shows no part of it.
func TestDatabaseTransportRefusesAnUnclearURL(t *testing.T) {
	t.Parallel()

	const placeholder = "placeholder"

	raw := strings.Replace(
		fakecred.URL("postgres", "app", placeholder, "db.example", "app"), placeholder, "x@"+usageCanary, 1,
	)

	_, err := cli.DatabaseTransport(cli.DatabaseSettings{URL: raw, AllowInsecure: true})
	err = cli.NameSource(err, func(*cli.Setting) cli.Source { return cli.SourceEnv })

	if !errors.Is(err, cli.ErrDatabaseUnclear) {
		t.Fatalf("DatabaseTransport = %v, want ErrDatabaseUnclear", err)
	}

	for _, want := range []string{"--database (DUSTPAN_DATABASE), set by the variable", "encode @ as %40 in the password"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %q, want %q", err, want)
		}
	}

	if form := leak(err.Error(), usageCanary); form != "" {
		t.Errorf("the error shows %s of the URL: %v", form, err)
	}
}
