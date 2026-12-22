package main_test

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// command is the built perfcompare, in the directory work with its input files.
// The fake commands of testdata/bin are in its PATH, and they keep their state
// in the directory gh.
type command struct {
	gh, work string
}

func newCommand(t *testing.T) command {
	t.Helper()

	c := command{gh: t.TempDir(), work: t.TempDir()}

	build := exec.CommandContext(t.Context(), "go", "install", ".")
	build.Env = append(build.Environ(), "GOBIN="+c.work)

	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go install: %v\n%s", err, out)
	}

	c.tracker(t, "[]", "")

	return c
}

func write(t *testing.T, path, content string) string {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

// tracker sets the answer of gh issue list and the verb that fails, and clears
// the log.
func (c command) tracker(t *testing.T, issues, fail string) {
	t.Helper()
	write(t, filepath.Join(c.gh, "issues"), issues)
	write(t, filepath.Join(c.gh, "fail"), fail)
	write(t, filepath.Join(c.gh, "log"), "")
}

func (c command) log(t *testing.T) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(c.gh, "log"))
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

// output is what one run of the command gave.
type output struct {
	status         int
	stdout, stderr string
}

// run runs perfcompare in the directory work. The arguments come from the shell
// variables of the script, as in the workflow.
func (c command) run(t *testing.T, stdin string, cmd *exec.Cmd, env ...string) output {
	t.Helper()

	cmd.Dir = c.work

	return c.exec(t, stdin, cmd, env...)
}

// exec runs a command with the fake commands in its PATH and no other variable
// than env.
func (c command) exec(t *testing.T, stdin string, cmd *exec.Cmd, env ...string) output {
	t.Helper()

	bin, err := filepath.Abs(filepath.Join("testdata", "bin"))
	if err != nil {
		t.Fatal(err)
	}

	var stdout, stderr strings.Builder

	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &stdout, &stderr
	cmd.Env = append([]string{
		"PATH=" + bin + ":/usr/bin:/bin", "FAKE_DIR=" + c.gh, "FAKE_BINARY=" + filepath.Join(c.work, "perfcompare"),
	}, env...)

	err = cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return output{status: exit.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
	}

	if err != nil {
		t.Fatal(err)
	}

	return output{status: 0, stdout: stdout.String(), stderr: stderr.String()}
}

const (
	measured = `[{"name":"a.x","max":11,"unit":"ms","scope":"load"}]`
	author   = `"author":{"is_bot":true,"login":"app/github-actions"}`
	issueX   = `[{"number":6,"title":"[nightly-perf] a.x2",` + author + `},` +
		`{"number":7,"title":"[nightly-perf] a.x",` + author + `}]`
	foreignX = `[{"number":7,"title":"[nightly-perf] a.x",` +
		`"author":{"id":"U_1","is_bot":false,"login":"stranger","name":""}}]`
	summary  = "| a.x | max | 11 | 10 | ms | load | 42 |"
	listCall = "call\narg issue\narg list\narg --state\narg open\narg --app\narg github-actions\n" +
		"arg --search\narg \"[nightly-perf] a.x\" in:title\narg --json\narg number,title,author\narg --limit\narg 100\n"
	bodyStart = "arg --body-file\narg -\nstdin a.x is over its budget in run 42.\n"
)

func budget(peak string) string {
	return `{"a.x":{"max":` + peak + `,"unit":"ms","scope":"load"}}`
}

// fullPage is a list of as many issues as Find asks for. None has the title.
func fullPage() string {
	issue := `{"number":1,"title":"[nightly-perf] a.x2",` + author + `}`

	return "[" + strings.Repeat(issue+",", 99) + issue + "]"
}

func TestCheckExitStatus(t *testing.T) {
	t.Parallel()

	c := newCommand(t)

	for _, tc := range []struct {
		name, budgets, measurements, runID, issues, fail string
		status                                           int
		stdout, stderr                                   string
		// calls are parts of the gh log, in order. None means no call.
		calls []string
	}{
		{"no budget", `{}`, measured, "42", `[]`, "", 0, "1 record-only", "", nil},
		{"within budget", budget("11"), measured, "42", `[]`, "", 0, "No measurement is over", "", []string{listCall}},
		{"recovery", budget("11"), measured, "42", issueX, "", 0, "No measurement is over", "", []string{
			listCall, "arg comment\narg 7\narg --body-file\narg -\nstdin Recovered: a.x", "arg close\narg 7\n",
		}},
		{"breach", budget("10"), measured, "42", `[]`, "", 1, summary, "gh run view 42", []string{
			listCall, "arg create\narg --title\narg [nightly-perf] a.x\n" + bodyStart,
		}},
		{"repeat breach", budget("10"), measured, "42", issueX, "", 1, summary, "gh run view 42", []string{
			listCall, "arg comment\narg 7\n" + bodyStart,
		}},
		{"breach with the issue of a stranger", budget("10"), measured, "42", foreignX, "", 1, summary, "", []string{
			listCall, "arg create\n",
		}},
		{"recovery with the issue of a stranger", budget("11"), measured, "42", foreignX, "", 0, "", "", []string{listCall}},
		{"full issue list", budget("10"), measured, "42", fullPage(), "", 2, summary, "the issue list is full", []string{listCall}},
		{"breach and gh fails", budget("10"), measured, "42", `[]`, "create", 2, summary, "1 of 1 measurements are over budget", []string{
			listCall, "arg create\n",
		}},
		{"gh fails", budget("10"), measured, "42", `[]`, "create", 2, summary, `boom\n::error::forged\n`, []string{
			listCall, "arg create\n",
		}},
		{"stale budget", `{"b":{"max":1,"unit":"ms","scope":"load"}}`, measured, "42", `[]`, "", 0, "with no measurement:\n\n- b\n", "budget b\n", nil},
		{"no measurement", budget("10"), `[]`, "42", `[]`, "", 2, "", "no measurement", nil},
		{"bad measurements", budget("10"), `x`, "42", `[]`, "", 2, "", "decode", nil},
		{"bad budgets", budget("-1"), measured, "42", `[]`, "", 2, "", "negative", nil},
		{"unit mismatch", strings.Replace(budget("10"), "ms", "s", 1), measured, "42", `[]`, "", 2, "", "a.x", nil},
		{"hostile run id", budget("10"), measured, "42`; id", `[]`, "", 2, "", "the run id must hold only", nil},
		{"no run id", budget("10"), measured, "", `[]`, "", 2, "", "check needs -run-id", nil},
	} {
		c.tracker(t, tc.issues, tc.fail)

		write(t, filepath.Join(c.work, "b.json"), tc.budgets)
		write(t, filepath.Join(c.work, "m.json"), tc.measurements)

		got := c.run(t, "", exec.CommandContext(t.Context(), "sh", "-c",
			`exec ./perfcompare check -budgets b.json -run-id "$RUN_ID" -issues m.json`), "RUN_ID="+tc.runID)
		if got.status != tc.status || !strings.Contains(got.stdout, tc.stdout) ||
			!strings.Contains(got.stderr, tc.stderr) {
			t.Errorf(
				"%s: exit %d, want %d\nstdout: %s\nstderr: %s",
				tc.name,
				got.status,
				tc.status,
				got.stdout,
				got.stderr,
			)
		}

		log := c.log(t)
		if len(tc.calls) == 0 && log != "" {
			t.Errorf("%s: gh was called:\n%s", tc.name, log)
		}

		rest := log

		for _, call := range tc.calls {
			_, after, found := strings.Cut(rest, call)
			if !found {
				t.Errorf("%s: gh log lacks %q after the earlier calls:\n%s", tc.name, call, log)
			}

			rest = after
		}
	}
}

// Without -issues the command calls no gh and still reports the breach.
func TestCheckWithoutIssues(t *testing.T) {
	t.Parallel()

	c := newCommand(t)

	write(t, filepath.Join(c.work, "b.json"), budget("10"))
	write(t, filepath.Join(c.work, "m.json"), measured)

	got := c.run(t, "", exec.CommandContext(t.Context(), "./perfcompare",
		"check", "-budgets", "b.json", "-run-id", "42", "m.json"))
	if log := c.log(t); got.status != 1 || log != "" {
		t.Errorf("exit %d, want 1. gh log, want none: %s", got.status, log)
	}
}

func TestExtract(t *testing.T) {
	t.Parallel()

	c := newCommand(t)
	write(t, filepath.Join(c.work, "b.json"), `{}`)

	extract := func(stdin, command string) output {
		return c.run(
			t,
			stdin,
			exec.CommandContext(t.Context(), "sh", "-c", `exec ./perfcompare "$COMMAND"`),
			"COMMAND="+command,
		)
	}

	for command, file := range map[string]string{
		"extract-load": "load.json", "extract-soak": "soak.csv", "extract-faults": "faults.jsonl",
	} {
		report, err := fs.ReadFile(os.DirFS(filepath.Join("..", "..", "perf", "compare", "testdata")), file)
		if err != nil {
			t.Fatal(err)
		}

		extracted := extract(string(report), command)
		if extracted.status != 0 {
			t.Errorf("%s: exit %d: %s", command, extracted.status, extracted.stderr)
		}

		write(t, filepath.Join(c.work, "m.json"), extracted.stdout)

		checked := c.run(t, "", exec.CommandContext(t.Context(), "./perfcompare",
			"check", "-budgets", "b.json", "-run-id", "42", "m.json"))
		if checked.status != 0 {
			t.Errorf("check of %s: exit %d: %s", command, checked.status, checked.stderr)
		}

		if bad := extract("{}", command); bad.status != 2 || bad.stdout != "" {
			t.Errorf("%s of a bad report: exit %d, want 2. Output, want none: %s", command, bad.status, bad.stdout)
		}
	}

	for _, cmd := range []*exec.Cmd{
		exec.CommandContext(t.Context(), "./perfcompare"),
		exec.CommandContext(t.Context(), "./perfcompare", "unknown"),
		exec.CommandContext(t.Context(), "./perfcompare", "check", "-unknown"),
	} {
		if got := c.run(t, "", cmd); got.status != 2 {
			t.Errorf("%q: exit %d, want 2", cmd.Args, got.status)
		}
	}
}

// An empty file must not hide behind the figures of another file.
func TestCheckEmptyFile(t *testing.T) {
	t.Parallel()

	c := newCommand(t)
	write(t, filepath.Join(c.work, "b.json"), `{}`)
	write(t, filepath.Join(c.work, "full.json"), measured)

	for _, in := range []string{`[]`, `null`} {
		write(t, filepath.Join(c.work, "empty.json"), in)

		got := c.run(t, "", exec.CommandContext(t.Context(), "./perfcompare",
			"check", "-budgets", "b.json", "-run-id", "42", "full.json", "empty.json"))
		if got.status != 2 || !strings.Contains(got.stderr, "empty.json") {
			t.Errorf("%s: exit %d, want 2 and the file name: %s", in, got.status, got.stderr)
		}
	}
}
