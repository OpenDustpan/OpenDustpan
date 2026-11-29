package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestJobStepsValidate checks the command on a good file and on hostile
// files. It starts no server: the command reads one local file.
func TestJobStepsValidate(t *testing.T) {
	t.Parallel()

	// tooLarge is a good steps file with trailing white space, one byte
	// above the size limit: only the size check refuses it.
	good := `{"steps":[{"name":"say","args":["echo"]}]}`
	tooLarge := good + strings.Repeat(" ", maxStepsFileBytes+1-len(good))

	cases := []struct {
		name    string
		body    string
		wantOut string
		invalid bool
	}{
		{"good file", `{"steps":[{"name":"say","args":["echo","a; rm -rf x"]}]}`, "1 step is valid", false},
		{
			"two good steps", `{"steps":[{"name":"a","args":["echo"]},{"name":"b","args":["echo"]}]}`,
			"2 steps are valid", false,
		},
		{"zero args", `{"steps":[{"name":"bad","args":[]}]}`, `"code":"launcher.step-invalid"`, true},
		{"relative program", `{"steps":[{"name":"bad","args":["./run"]}]}`, `"step":"bad"`, true},
		{"unclean program", `{"steps":[{"name":"bad","args":["/usr/../bin/sh"]}]}`, "not a clean absolute path", true},
		{"nul byte", `{"steps":[{"name":"bad","args":["sh","a\u0000b"]}]}`, "NUL byte", true},
		{"not JSON", `{`, "not valid JSON", true},
		{"no steps", `{"steps":[]}`, "no steps", true},
		{"bad name", `{"steps":[{"name":"../x","args":["sh"]}]}`, "the step name is not valid", true},
		{"too large", tooLarge, "too large", true},
		{"padded name", `{"steps":[{"name":" build","args":["sh"]}]}`, "the step name is not valid", true},
		{"empty name", `{"steps":[{"name":"","args":["sh"]}]}`, `"step":"","code":"launcher.step-invalid"`, true},
		{"missing file", "", `"code":"launcher.step-invalid"`, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := stepsFile(t, tc.body)

			var stdout, stderr bytes.Buffer

			err := runJobStepsValidate(t.Context(), []string{path}, &stdout, &stderr)

			exit, isExit := errors.AsType[jobStepsValidateExitError](err)
			if tc.invalid != isExit || (isExit && exit.code != 2) || (!tc.invalid && err != nil) {
				t.Fatalf("err = %v, want invalid %t with exit code 2", err, tc.invalid)
			}

			if !strings.Contains(stdout.String(), tc.wantOut) {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tc.wantOut)
			}
		})
	}
}

// TestExitCodeOfJobStepsValidate checks the exit code that main takes from the
// validate command: 2 for a bad file, 0 for a good file, 1 for another error.
func TestExitCodeOfJobStepsValidate(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		body string
		want int
	}{
		{"bad file", `{"steps":[]}`, 2},
		{"good file", `{"steps":[{"name":"say","args":["echo"]}]}`, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			err := runJobStepsValidate(t.Context(), []string{stepsFile(t, tc.body)}, &stdout, &stderr)

			if got := exitCode(err); got != tc.want {
				t.Fatalf("exitCode(%v) = %d, want %d", err, got, tc.want)
			}
		})
	}

	if got := exitCode(os.ErrNotExist); got != 1 {
		t.Fatalf("exitCode(other error) = %d, want 1", got)
	}
}

// stepsFile returns the path of a steps file in a new directory. The file
// holds body, and does not exist when body is empty.
func stepsFile(t *testing.T, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "steps.json")
	if body == "" {
		return path
	}

	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	return path
}

// TestJobStepsValidateNeedsOneFile checks the usage error.
func TestJobStepsValidateNeedsOneFile(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer

	if err := runJobStepsValidate(t.Context(), nil, &out, &out); !errors.Is(err, errJobStepsUsage) {
		t.Fatalf("err = %v, want the usage error", err)
	}
}
