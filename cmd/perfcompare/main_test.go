package main_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGh is a gh command that writes its arguments, one in each line, and its
// standard input to a log. It answers the issue list from a file. It fails on
// the verb in the file "fail".
const fakeGh = `#!/bin/sh
dir=$(dirname "$0")
{
	printf 'call\n'
	printf 'arg %s\n' "$@"
	sed 's/^/stdin /'
} >>"$dir/log"
if [ "$2" = "$(cat "$dir/fail")" ]; then
	printf 'boom\n::error::forged\n' >&2
	exit 1
fi
if [ "$2" = list ]; then
	cat "$dir/issues"
fi
`

// command is the built perfcompare with a fake gh in its PATH.
type command struct {
	binary, gh, work string
}

func newCommand(t *testing.T) command {
	t.Helper()

	c := command{binary: filepath.Join(t.TempDir(), "perfcompare"), gh: t.TempDir(), work: t.TempDir()}

	build := exec.CommandContext(t.Context(), "go", "build", "-o", c.binary, ".") //nolint:gosec // A fixed command.
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	//nolint:gosec // A script must be executable.
	if err := os.WriteFile(filepath.Join(c.gh, "gh"), []byte(fakeGh), 0o700); err != nil {
		t.Fatal(err)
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

func (c command) run(t *testing.T, stdin string, args ...string) output {
	t.Helper()

	var stdout, stderr strings.Builder

	cmd := exec.CommandContext(t.Context(), c.binary, args...) //nolint:gosec // The binary that newCommand built.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &stdout, &stderr
	cmd.Env = []string{"PATH=" + c.gh + ":/usr/bin:/bin"}

	err := cmd.Run()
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
	issueX   = `[{"number":6,"title":"[nightly-perf] a.x2"},{"number":7,"title":"[nightly-perf] a.x"}]`
	summary  = "| a.x | max | 11 | 10 | ms | load | 42 |"
	listCall = "call\narg issue\narg list\narg --state\narg open\narg --search\n" +
		"arg \"[nightly-perf] a.x\" in:title\narg --json\narg number,title\narg --limit\narg 100\n"
	bodyStart = "arg --body-file\narg -\nstdin a.x is over its budget in run 42.\n"
)

func budget(peak string) string {
	return `{"a.x":{"max":` + peak + `,"unit":"ms","scope":"load"}}`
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
		{"gh fails", budget("10"), measured, "42", `[]`, "create", 2, summary, `boom\n::error::forged\n`, []string{
			listCall, "arg create\n",
		}},
		{"stale budget", `{"b":{"max":1,"unit":"ms","scope":"load"}}`, measured, "42", `[]`, "", 0, "", "budget b\n", nil},
		{"no measurement", budget("10"), `[]`, "42", `[]`, "", 2, "", "no measurement", nil},
		{"bad measurements", budget("10"), `x`, "42", `[]`, "", 2, "", "decode", nil},
		{"bad budgets", budget("-1"), measured, "42", `[]`, "", 2, "", "negative", nil},
		{"unit mismatch", strings.Replace(budget("10"), "ms", "s", 1), measured, "42", `[]`, "", 2, "", "a.x", nil},
		{"hostile run id", budget("10"), measured, "42`; id", `[]`, "", 2, "", "the run id must hold only", nil},
		{"no run id", budget("10"), measured, "", `[]`, "", 2, "", "check needs -run-id", nil},
	} {
		c.tracker(t, tc.issues, tc.fail)

		got := c.run(t, "", "check", "-budgets", write(t, filepath.Join(c.work, "b.json"), tc.budgets),
			"-run-id", tc.runID, "-issues", write(t, filepath.Join(c.work, "m.json"), tc.measurements))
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

	got := c.run(t, "", "check", "-budgets", write(t, filepath.Join(c.work, "b.json"), budget("10")),
		"-run-id", "42", write(t, filepath.Join(c.work, "m.json"), measured))
	if log := c.log(t); got.status != 1 || log != "" {
		t.Errorf("exit %d, want 1. gh log, want none: %s", got.status, log)
	}
}

func TestExtract(t *testing.T) {
	t.Parallel()

	c := newCommand(t)

	for command, file := range map[string]string{
		"extract-load": "load.json", "extract-soak": "soak.csv", "extract-faults": "faults.jsonl",
	} {
		//nolint:gosec // The file is one of the names above.
		report, err := os.ReadFile(filepath.Join("..", "..", "perf", "compare", "testdata", file))
		if err != nil {
			t.Fatal(err)
		}

		extracted := c.run(t, string(report), command)
		if extracted.status != 0 {
			t.Errorf("%s: exit %d: %s", command, extracted.status, extracted.stderr)
		}

		checked := c.run(t, "", "check", "-budgets", filepath.Join("..", "..", "perf", "budgets.json"),
			"-run-id", "42", write(t, filepath.Join(c.work, "m.json"), extracted.stdout))
		if checked.status != 0 {
			t.Errorf("check of %s: exit %d: %s", command, checked.status, checked.stderr)
		}

		if bad := c.run(t, "{}", command); bad.status != 2 || bad.stdout != "" {
			t.Errorf("%s of a bad report: exit %d, want 2. Output, want none: %s", command, bad.status, bad.stdout)
		}
	}

	for _, args := range [][]string{nil, {"unknown"}, {"check", "-unknown"}} {
		if got := c.run(t, "", args...); got.status != 2 {
			t.Errorf("perfcompare %q: exit %d, want 2", args, got.status)
		}
	}
}
