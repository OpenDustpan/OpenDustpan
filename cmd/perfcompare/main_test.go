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
// The fake commands of testdata/bin are in its PATH.
type command struct {
	work string
}

func newCommand(t *testing.T) command {
	t.Helper()

	c := command{work: t.TempDir()}

	build := exec.CommandContext(t.Context(), "go", "install", ".")
	build.Env = append(build.Environ(), "GOBIN="+c.work)

	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go install: %v\n%s", err, out)
	}

	return c
}

func write(t *testing.T, path, content string) string {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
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
		"PATH=" + bin + ":/usr/bin:/bin", "FAKE_DIR=" + c.work, "FAKE_BINARY=" + filepath.Join(c.work, "perfcompare"),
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

const measured = `[{"name":"a.x","max":11,"unit":"ms","scope":"load"}]`

func budget(peak string) string {
	return `{"a.x":{"max":` + peak + `,"unit":"ms","scope":"load"}}`
}

// The binary gives the exit status that the workflow reads. With -issues and
// without the two variables it fails before any request.
func TestCheckExitStatus(t *testing.T) {
	t.Parallel()

	c := newCommand(t)
	write(t, filepath.Join(c.work, "m.json"), measured)

	const first = "GITHUB_RUN_ATTEMPT=1"

	all := []string{"GITHUB_REPOSITORY=o/r", "GITHUB_TOKEN=t"}

	for _, tc := range []struct {
		name, budgets, flag string
		status              int
		stderr              string
		env                 []string
	}{
		{"no breach", budget("11"), "", 0, "", nil},
		{"breach", budget("10"), "", 1, "gh run view 42", nil},
		{"bad budgets", budget("-1"), "", 2, "negative", nil},
		{"repeated run", budget("10"), "-issues", 2, "start a new run", append(all, "GITHUB_RUN_ATTEMPT=2")},
		{"unknown attempt", budget("10"), "-issues", 2, "start a new run", all},
		{"no token", budget("10"), "-issues", 2, "set GITHUB_TOKEN", []string{first, "GITHUB_REPOSITORY=o/r"}},
		{"no repository", budget("10"), "-issues", 2, "set GITHUB_REPOSITORY", []string{first, "GITHUB_TOKEN=t"}},
	} {
		write(t, filepath.Join(c.work, "b.json"), tc.budgets)

		got := c.run(t, "", exec.CommandContext(t.Context(), "sh", "-c",
			`exec ./perfcompare check -budgets b.json -run-id 42 $ISSUES m.json`), append(tc.env, "ISSUES="+tc.flag)...)
		if got.status != tc.status || !strings.Contains(got.stderr, tc.stderr) {
			t.Errorf("%s: exit %d, want %d and %q: %s", tc.name, got.status, tc.status, tc.stderr, got.stderr)
		}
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
