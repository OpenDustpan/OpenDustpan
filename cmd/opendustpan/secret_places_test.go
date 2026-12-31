package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/internal/fakecred"
)

// secretRow is one setting of one command in TestNoPlaceShowsASecret.
type secretRow struct {
	command *cli.Command
	setting *cli.Setting
}

// secretRows answers a row for each setting of each command, and a row for each
// declared variable that no command lists: a row of dev for the variables of
// dev, and else a row of serve. The rows come from the
// declarations, so a new setting is in the table with no edit.
func secretRows() []secretRow {
	commands := commandTable()
	listed := map[string]bool{}
	byPath := map[string]*cli.Command{}

	var out []secretRow

	for i := range commands {
		command := &commands[i]
		byPath[strings.Join(command.Path, " ")] = command

		for _, s := range command.Settings {
			listed[s.Env] = true
			out = append(out, secretRow{command: command, setting: s})
		}
	}

	for _, s := range cli.Settings {
		if s.Flag == "" && s.Env != "" && !listed[s.Env] {
			command := byPath[commandServe]
			if slices.Contains(cli.DevEnvs(), s) {
				command = byPath["dev"]
			}

			out = append(out, secretRow{command: command, setting: s})
		}
	}

	return out
}

// malformedSecrets answers values that hold the canary in the forms that the
// parsers of the start refuse: text, a control character, base64, and URLs
// that net/url or the database driver puts in its error.
func malformedSecrets(s *cli.Setting) []string {
	return append(
		badValues(s),
		usageCanary,
		usageCanary+"\x01",
		usageCanary+"\r\nX="+usageCanary,
		"X-Token="+usageCanary+"%zz",
		usageCanary+"=%zz",
		usageCanary+"=\x01",
		usageCanary+" x=y",
		usageCanary+"=a,"+usageCanary+"=b",
		"https://%zz"+usageCanary,
		"https://host.example:"+usageCanary,
		fakecred.URL("postgres", "app", usageCanary, "db.example:x", "app"),
		"postgres://db.example/app?application_name=a="+usageCanary,
		"postgres://db.example/app?connect_timeout="+usageCanary,
	)
}

// secretContents answers the contents of a file that holds the canary.
func secretContents() []string {
	return []string{
		usageCanary + "\n",
		usageCanary + "\x01\n",
		usageCanary + "=%zz\n",
		usageCanary + " x=y\n",
		usageCanary + "=a\n" + usageCanary + "=b\n",
		`{"database": "` + usageCanary,
		`{"log-level": "` + usageCanary + `"}`,
		"-----BEGIN CERTIFICATE-----\n" + usageCanary + "\n-----END CERTIFICATE-----\n",
	}
}

// placeOutput runs args and answers all that a person can see: the output, the
// log, the error, and the text of a panic.
func placeOutput(ctx context.Context, args []string) string {
	return seen(func(out io.Writer) error { return run(ctx, args, out, out) })
}

// seen answers what do writes, and the text of its error or of its panic.
func seen(do func(out io.Writer) error) string {
	var (
		out     lockedBuffer
		failure string
	)

	func() {
		defer func() {
			if p := recover(); p != nil {
				failure = fmt.Sprint(p)
			}
		}()

		if err := do(&out); err != nil {
			failure = err.Error()
		}
	}()

	return out.String() + failure
}

// secretArgs answers the arguments that make the command of r read each of its
// secrets, without the setting of r.
func secretArgs(t *testing.T, r secretRow) []string {
	t.Helper()

	path := strings.Join(r.command.Path, " ")

	if path != commandServe {
		args := slices.Clone(r.command.Path)

		defaults := commandDefaults(t)
		for _, other := range r.command.Settings {
			if good, ok := defaults[other.Flag]; ok && other.Flag != r.setting.Flag {
				args = append(args, "--"+other.Flag+"="+good)
			}
		}

		return args
	}

	good := companions(t, r.setting)
	maps.Copy(good, ldapCompanions("ldap-url"))
	maps.Copy(good, map[string]string{
		"oidc-issuer": "https://id.example", "oidc-provider": "corp-oidc", "oidc-client-id": "app",
		"public-url": "https://dustpan.example",
	})
	good["listen"] = busyAddress(t)
	delete(good, r.setting.Flag)

	args := append([]string{commandServe}, flagArgs(good)...)

	for _, name := range []string{"audit-sink", "log-sink"} {
		if r.setting.Flag != name {
			args = append(
				args,
				"--"+name+"=hook=webhook:https://hooks.example/x",
				"--"+name+"=otlp=otlp:https://otlp.example",
			)
		}
	}

	return args
}

// busyAddress answers an address that another listener uses. The start opens
// its listener after it reads each secret, and then stops there.
func busyAddress(t *testing.T) string {
	t.Helper()

	var config net.ListenConfig

	listener, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Errorf("close the listener: %v", err)
		}
	})

	return listener.Addr().String()
}

// setGoodSecrets sets each secret variable to a good value, and then clears
// the variables that win over the one of s.
func setGoodSecrets(t *testing.T, s *cli.Setting) {
	t.Helper()

	for env, value := range map[string]string{
		"DUSTPAN_ADMIN_TOKEN":          adminTestToken,
		"DUSTPAN_LDAP_BIND_PASSWORD":   "reader-password",
		"DUSTPAN_OIDC_CLIENT_SECRET":   "client-secret",
		"DUSTPAN_AUDIT_WEBHOOK_SECRET": strings.Repeat("0", 64),
		"DUSTPAN_LOG_WEBHOOK_SECRET":   strings.Repeat("0", 64),
	} {
		t.Setenv(env, value)
	}

	if direct, ok := strings.CutSuffix(s.Env, "_FILE"); ok {
		t.Setenv(direct, "")
	}
}

// placeContext answers the context of a run. The start of serve ends at
// the address in use. Each other command gets a context that has ended, so that
// it sends no request.
func placeContext(t *testing.T, r secretRow) (context.Context, context.CancelFunc) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), shutdownWait)
	if strings.Join(r.command.Path, " ") != commandServe {
		cancel()
	}

	return ctx, cancel
}

// checkPlace fails when output holds the canary.
func checkPlace(t *testing.T, place, output string) {
	t.Helper()

	if form := leak(output, usageCanary); form != "" {
		t.Errorf("%s shows %s of the value:\n%s", place, form, output)
	}
}

// TestNoPlaceShowsASecret sends the canary through each place where the value
// of a setting can reach a person, for each declared setting that can hold a
// secret, and as the content of a file for each declared setting:
//
//   - a flag before the command, and a URL in its place
//   - a refused or accepted value from the flag, the variable, the file of the
//     setting and the configuration file, and a URL that does not parse
//   - the usage text, after -h and after a wrong flag
//   - a panic: placeOutput adds its text to the output
//
// Settings that are not sensitive can show an accepted value, so the walks of
// the refusals check those. A process with only the worker component does not
// check the settings that only the api component reads, so the worker rows send
// the canary through each of them that is not sensitive too.
func TestNoPlaceShowsASecret(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	for _, c := range secretCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("DUSTPAN_ADMIN_TOKEN", adminTestToken)

			switch {
			case c.worker:
				checkWorkerValue(t, c.row, c.text)
			case c.content:
				checkSecretContent(t, c.row, c.text)
			default:
				checkSecretValue(t, c.row, c.text)
			}
		})
	}
}

// secretCase is one text for one row of the table.
type secretCase struct {
	row  secretRow
	name string
	text string
	// content reports that text is the content of a file, not the value.
	content bool
	// worker reports that the process runs only the worker component.
	worker bool
}

// secretCases answers the cases of each row: the values for a setting that can
// hold a secret, and the contents of a file for each setting.
func secretCases() []secretCase {
	var out []secretCase

	for _, r := range secretRows() {
		if r.setting.StepInput {
			continue
		}

		name := strings.Join(r.command.Path, " ") + "/" + settingID(r.setting)

		if r.setting.Sensitive {
			for i, value := range malformedSecrets(r.setting) {
				out = append(out, secretCase{r, name + "/value/" + strconv.Itoa(i), value, false, false})
			}
		}

		for i, content := range secretContents() {
			out = append(out, secretCase{r, name + "/content/" + strconv.Itoa(i), content, true, false})
		}

		out = append(out, workerCases(r, name)...)
	}

	return out
}

// workerCases answers the cases of a process with only the worker component,
// which does not read a setting of the API.
func workerCases(r secretRow, name string) []secretCase {
	if cli.ComponentOnly(r.setting.Flag) != cli.ComponentAPI || r.setting.Kind != cli.KindString {
		return nil
	}

	var out []secretCase

	for i, value := range workerValues(r) {
		out = append(out, secretCase{r, name + "/worker/" + strconv.Itoa(i), value, false, true})
	}

	return out
}

// checkSecretValue sends value for the setting of r through each place.
func checkSecretValue(t *testing.T, r secretRow, value string) {
	t.Helper()

	setGoodSecrets(t, r.setting)

	args := secretArgs(t, r)
	operands := commandOperands()[strings.Join(r.command.Path, " ")]

	ctx, cancel := placeContext(t, r)
	defer cancel()

	if name := r.setting.Flag; name != "" {
		assigned := "--" + name + "=" + value

		// A person can write another character in the place of =, or none.
		for _, joined := range []string{"--" + name + ":" + value, "--" + name + value, "--" + value, "-" + value} {
			checkPlace(t, "the name of a flag", placeOutput(ctx, slices.Concat(args, []string{joined})))
			checkPlace(
				t,
				"the name of a flag with a value",
				placeOutput(ctx, slices.Concat(args, []string{joined + "=x"})),
			)
		}

		checkPlace(t, "a flag before the command", placeOutput(ctx, append([]string{assigned}, args...)))
		checkPlace(
			t,
			"a flag and its value before the command",
			placeOutput(ctx, append([]string{"--" + name, value}, args...)),
		)
		checkPlace(t, "a value in the place of the command", placeOutput(ctx, append([]string{value}, args...)))
		checkPlace(t, "the flag", placeOutput(ctx, slices.Concat(args, []string{assigned}, operands)))
		checkPlace(
			t,
			"a value after an empty flag",
			placeOutput(ctx, slices.Concat(args, []string{"--" + name + "=", value})),
		)
		checkPlace(t, "the usage text after the flag", placeOutput(ctx, slices.Concat(args, []string{assigned, "-h"})))
		checkPlace(
			t,
			"a wrong flag after the flag",
			placeOutput(ctx, slices.Concat(args, []string{assigned, "--databse"})),
		)
	}

	if name := r.setting.File; name != "" && strings.Join(r.command.Path, " ") == commandServe {
		config := "--config=" + writeConfig(t, configWith(t, r.setting, value))
		checkPlace(t, "the configuration file", placeOutput(ctx, append(slices.Clone(args), config)))
	}

	if r.setting.Env != "" {
		t.Setenv(r.setting.Env, value)

		checkPlace(t, "a variable before the command", placeOutput(ctx, []string{r.setting.Env + "=" + value, "serve"}))
		checkPlace(t, "the variable", placeOutput(ctx, slices.Concat(args, operands)))
		checkPlace(t, "the usage text", placeOutput(ctx, append(slices.Clone(args), "-h")))
		checkPlace(t, "a wrong flag", placeOutput(ctx, append(slices.Clone(args), "--databse")))
	}
}

// workerValues answers the values that a worker gets for the setting of r. A
// URL setting refuses a bad URL in each process, so it gets one good URL.
func workerValues(r secretRow) []string {
	if strings.Join(r.command.Path, " ") != commandServe {
		return nil
	}

	if r.setting.URL {
		return []string{"https://" + usageCanary + ".example"}
	}

	return []string{badText, usageCanary}
}

// checkWorkerValue starts serve with only the worker component and value for
// the setting of r, from each source. The worker does not use the setting, so
// it must start, and its log must show the setting as set with the source.
func checkWorkerValue(t *testing.T, r secretRow, value string) {
	t.Helper()

	good := companions(t, cli.ByFlag("components"))
	good["components"] = "worker"
	good["listen"] = busyAddress(t)

	args := append([]string{commandServe}, flagArgs(good)...)

	check := func(source cli.Source, args []string) {
		t.Helper()

		// A start clears each secret variable after it reads it.
		setGoodSecrets(t, r.setting)

		ctx, cancel := placeContext(t, r)
		defer cancel()

		output := placeOutput(ctx, args)
		checkPlace(t, "the worker with the "+string(source), output)

		line := `"key":"` + r.setting.Name() + `","value":"set","layer":"` + string(source) + `"`
		if !strings.Contains(output, line) || !strings.Contains(output, "address already in use") {
			t.Errorf("the worker does not start with %s from the %s, or its log has no line %s:\n%s",
				r.setting.Name(), source, line, output)
		}
	}

	check(cli.SourceFlag, append(slices.Clone(args), "--"+r.setting.Flag+"="+value))
	check(cli.SourceFile, append(slices.Clone(args), "--config="+writeConfig(t, configWith(t, r.setting, value))))

	t.Setenv(r.setting.Env, value)
	check(cli.SourceEnv, args)
}

// checkSecretContent gives the setting of r the path of a file that holds
// content. A file that a command reads by mistake is in the walk too: each
// setting gets the path, not only the ones that name a file.
func checkSecretContent(t *testing.T, r secretRow, content string) {
	t.Helper()

	setGoodSecrets(t, r.setting)

	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write the file: %v", err)
	}

	args := secretArgs(t, r)
	operands := commandOperands()[strings.Join(r.command.Path, " ")]

	ctx, cancel := placeContext(t, r)
	defer cancel()

	if r.setting.Flag != "" {
		flagged := slices.Concat(args, []string{"--" + r.setting.Flag + "=" + path}, operands)
		checkPlace(t, "the content of the file of the flag", placeOutput(ctx, flagged))
	}

	if r.setting.Env != "" {
		t.Setenv(r.setting.Env, path)
		checkPlace(t, "the content of the file of the variable", placeOutput(ctx, slices.Concat(args, operands)))
	}
}

// TestSecretPlacesReachEachSecret proves that the rows of the table reach the
// code that reads each secret variable of serve: a control character in the
// variable, or in the file of its _FILE form, stops the start with an error
// that names the variable. The errors of the administrator token and of the
// OTLP headers name the thing and not the variable.
func TestSecretPlacesReachEachSecret(t *testing.T) {
	t.Chdir(t.TempDir())

	for _, r := range secretRows() {
		s := r.setting
		direct, isFile := strings.CutSuffix(s.Env, "_FILE")

		if s.Flag != "" || strings.Join(r.command.Path, " ") != commandServe || !s.Sensitive && !isFile {
			continue
		}

		t.Run(s.Env, func(t *testing.T) {
			setGoodSecrets(t, s)

			value := usageCanary + "\x01"

			if isFile {
				path := filepath.Join(t.TempDir(), "secret")
				if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
					t.Fatalf("write the file: %v", err)
				}

				value = path
			}

			t.Setenv(s.Env, value)

			ctx, cancel := placeContext(t, r)
			defer cancel()

			output := placeOutput(ctx, secretArgs(t, r))
			checkPlace(t, "the start", output)

			names := []string{direct, "admin token: token too short", "each OTLP header is"}
			if !slices.ContainsFunc(names, func(name string) bool { return strings.Contains(output, name) }) {
				t.Errorf("the start does not refuse the value of %s:\n%s", s.Env, output)
			}
		})
	}
}

// TestSeenHoldsAPanic proves that the table reads the text of a panic.
func TestSeenHoldsAPanic(t *testing.T) {
	t.Parallel()

	output := seen(func(out io.Writer) error {
		if _, err := io.WriteString(out, "first "); err != nil {
			return fmt.Errorf("write: %w", err)
		}

		panic(usageCanary)
	})
	if output != "first "+usageCanary {
		t.Errorf("seen = %q, want the output and the text of the panic", output)
	}
}
