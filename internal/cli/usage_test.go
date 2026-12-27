package cli_test

import (
	"bytes"
	"flag"
	"os"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/fakecred"
)

// usageCanary is a value that no usage text may show.
const usageCanary = "canary-7f3a"

// usageOf returns the usage text that print writes for fs.
func usageOf(fs *flag.FlagSet, printText func()) string {
	var out bytes.Buffer

	fs.SetOutput(&out)
	printText()

	return out.String()
}

// TestARegisteredFlagHidesTheValueOfItsVariable puts a canary in the variable
// of each setting and reads the text of the flag package itself.
func TestARegisteredFlagHidesTheValueOfItsVariable(t *testing.T) {
	for _, s := range cli.Settings {
		if s.Flag == "" || s.Env == "" {
			continue
		}

		t.Run(s.Env, func(t *testing.T) {
			t.Setenv(s.Env, fakecred.URL("postgres", "app", usageCanary, "db.example", "/app"))

			var (
				text string
				list []string
			)

			texts := flag.NewFlagSet("text", flag.ContinueOnError)
			s.String(texts, &text)

			var looked string

			lookups := flag.NewFlagSet("lookup", flag.ContinueOnError)
			s.StringWith(lookups, &looked, os.LookupEnv)

			lists := flag.NewFlagSet("list", flag.ContinueOnError)
			s.List(lists, &list)

			if looked != text || !strings.Contains(text, usageCanary) ||
				!strings.Contains(strings.Join(list, " "), usageCanary) {
				t.Errorf("the flags read %q and %q, want the value of the variable", text, list)
			}

			for _, fs := range []*flag.FlagSet{texts, lookups, lists} {
				if strings.Contains(usageOf(fs, fs.PrintDefaults), usageCanary) {
					t.Errorf("the usage text of the %s flag shows the value of the variable", fs.Name())
				}
			}
		})
	}
}

// TestPrintDefaultsHidesTheValueOfAVariable sends a flag to PrintDefaults that
// another registration gave the value of its variable as its default.
func TestPrintDefaultsHidesTheValueOfAVariable(t *testing.T) {
	t.Parallel()

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	database := cli.ByFlag("database")
	fs.String(database.Flag, usageCanary, database.Help)

	got := usageOf(fs, func() { cli.PrintDefaults(fs, cli.Settings) })
	if strings.Contains(got, usageCanary) || !strings.Contains(got, "-database") {
		t.Errorf("PrintDefaults = %q, want the flag with no value", got)
	}
}

// TestUsageTextShowsTheDeclaredDefault keeps the usage text useful.
func TestUsageTextShowsTheDeclaredDefault(t *testing.T) {
	listen := cli.ByFlag("listen")
	insecure := cli.ByFlag("allow-insecure-database")

	t.Setenv(listen.Env, "10.0.0.1:1")
	t.Setenv(insecure.Env, "true")

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)

	var (
		text  string
		value bool
	)

	listen.String(fs, &text)

	if err := insecure.Bool(fs, &value); err != nil || !value {
		t.Fatalf("Bool = %t, %v, want the value of the variable", value, err)
	}

	got := usageOf(fs, fs.PrintDefaults)
	if !strings.Contains(got, listen.Default) || strings.Contains(got, "10.0.0.1") ||
		strings.Contains(got, "(default true)") {
		t.Errorf("usage text = %q, want the declared default %q", got, listen.Default)
	}
}

// TestANumberFlagHidesTheValueOfItsVariable uses a number, because a number
// flag shows -1 for any other text.
func TestANumberFlagHidesTheValueOfItsVariable(t *testing.T) {
	const number = 7315529

	cache := cli.ByFlag("blob-cache-bytes")
	t.Setenv(cache.Env, strconv.Itoa(number))

	fs := flag.NewFlagSet("serve", flag.ContinueOnError)

	var value int64

	cache.Int64(fs, &value)

	if value != number {
		t.Fatalf("the flag reads %d, want the value of the variable", value)
	}

	if got := usageOf(fs, fs.PrintDefaults); strings.Contains(got, strconv.Itoa(number)) {
		t.Errorf("usage text = %q, want no value of the variable", got)
	}
}
