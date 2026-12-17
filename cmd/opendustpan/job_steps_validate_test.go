package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"opendustpan.org/opendustpan/pkg/job"
)

// TestJobStepsValidateMatchesServerRules runs the command and the step-list
// check of the job package on the same hostile file. A difference between
// the command and the server rule fails it.
func TestJobStepsValidateMatchesServerRules(t *testing.T) {
	t.Parallel()

	valid := []stepFile{{Name: "plan", Args: []string{"tofu", "plan"}}}

	tests := []struct {
		name  string
		steps []stepFile
	}{
		{"good file", valid},
		{"an empty name", []stepFile{{Name: "", Args: []string{"tofu"}}}},
		{"a long name", []stepFile{{Name: strings.Repeat("a", job.MaxStepName+1), Args: []string{"tofu"}}}},
		{"a capital letter", []stepFile{{Name: "Plan", Args: []string{"tofu"}}}},
		{"a duplicate name", []stepFile{valid[0], valid[0]}},
		{
			"a duplicate before an invalid name",
			[]stepFile{valid[0], valid[0], {Name: "Bad", Args: []string{"tofu"}}},
		},
		{"too many steps with invalid names", make([]stepFile, job.MaxSteps+1)},
		{
			"a duplicate name and bad arguments",
			[]stepFile{valid[0], {Name: "plan", Args: []string{"bin/tofu"}}},
		},
		{"no argument", []stepFile{{Name: "plan", Args: nil}}},
		{
			"257 arguments",
			[]stepFile{{Name: "plan", Args: append([]string{"tofu"}, make([]string, job.MaxArgs)...)}},
		},
		{"a NUL byte", []stepFile{{Name: "plan", Args: []string{"tofu", "a\x00b"}}}},
		{"a relative program", []stepFile{{Name: "plan", Args: []string{"bin/tofu"}}}},
		{"a program with ..", []stepFile{{Name: "plan", Args: []string{"/usr/../bin/tofu"}}}},
		{
			"too many bytes",
			[]stepFile{{Name: "plan", Args: []string{"tofu", strings.Repeat("a", job.MaxArgsBytes)}}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			checkJobStepsFile(t, tt.steps)
		})
	}
}

// checkJobStepsFile runs the command and the job check on one steps file.
func checkJobStepsFile(t *testing.T, steps []stepFile) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "steps.json")
	raw, err := json.Marshal(steps)
	if err != nil {
		t.Fatalf("encode the steps file: %v", err)
	}

	if err = os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write the steps file: %v", err)
	}

	var stdout, stderr bytes.Buffer

	got := jobStepsValidate(t.Context(), []string{path}, &stdout, &stderr)
	want := job.ValidateSteps(jobStepsOf(steps))

	if want == nil {
		if got != nil {
			t.Fatalf("command = %v, job.ValidateSteps = nil", got)
		}

		if stdout.String() != "1 steps\n" {
			t.Fatalf("output = %q, want the step count", stdout.String())
		}

		return
	}

	if got == nil {
		t.Fatalf("command = nil, job.ValidateSteps = %v", want)
	}

	text := strings.TrimPrefix(got.Error(), stepInvalidCode+": ")
	if text != want.Error() {
		t.Fatalf("command text = %q, job.ValidateSteps text = %q", text, want.Error())
	}

	var coder exitCoder
	if !errors.As(got, &coder) || coder.ExitCode() != stepInvalidExit {
		t.Fatalf("command error = %v, want the exit code %d", got, stepInvalidExit)
	}
}

// TestJobStepsValidateReportsEachBadStep proves that a file with two bad
// steps gives one machine-readable error for each step and exits 2.
func TestJobStepsValidateReportsEachBadStep(t *testing.T) {
	t.Parallel()

	steps := []stepFile{
		{Name: "Plan", Args: []string{"tofu", "plan"}},
		{Name: "apply", Args: []string{"bin/tofu"}},
	}

	path := filepath.Join(t.TempDir(), "steps.json")
	raw, err := json.Marshal(steps)
	if err != nil {
		t.Fatalf("encode the steps file: %v", err)
	}

	if err = os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write the steps file: %v", err)
	}

	var stdout, stderr bytes.Buffer

	got := jobStepsValidate(t.Context(), []string{path}, &stdout, &stderr)
	if got == nil {
		t.Fatal("jobStepsValidate = nil error, want two refusals")
	}

	if count := strings.Count(got.Error(), stepInvalidCode); count != 2 {
		t.Fatalf("refusals = %q, want two errors with the code %q", got, stepInvalidCode)
	}

	for _, want := range []string{"step 0", "step 1"} {
		if !strings.Contains(got.Error(), want) {
			t.Fatalf("refusals = %q, want %q", got, want)
		}
	}

	var coder exitCoder
	if !errors.As(got, &coder) || coder.ExitCode() != stepInvalidExit {
		t.Fatalf("jobStepsValidate = %v, want the exit code %d", got, stepInvalidExit)
	}
}

// TestJobStepsValidateRefusesAHostileFile proves that a missing file, bad
// JSON, a field that the file does not hold, and a second JSON value each
// refuse the file with the code launcher.step-invalid.
func TestJobStepsValidateRefusesAHostileFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
	}{
		{"bad JSON", `[{"name":"plan","args":`},
		{"a role field", `[{"name":"plan","args":["tofu"],"role":"tool"}]`},
		{"two JSON values", `[{"name":"plan","args":["tofu"]}] [{"name":"apply","args":["tofu"]}]`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "steps.json")
			if err := os.WriteFile(path, []byte(tt.raw), 0o600); err != nil {
				t.Fatalf("write the steps file: %v", err)
			}

			checkRefusedFile(t, path)
		})
	}

	t.Run("a missing file", func(t *testing.T) {
		t.Parallel()

		checkRefusedFile(t, filepath.Join(t.TempDir(), "missing.json"))
	})

	t.Run("a file above the size limit", func(t *testing.T) {
		t.Parallel()

		// The steps are valid: only the size of the file refuses it. JSON
		// whitespace is not a value, so a reader with no size bound accepts
		// the file and the command prints the step count.
		raw := []byte(`[{"name":"plan","args":["tofu"]}]` + strings.Repeat(" ", stepsFileLimit))

		path := filepath.Join(t.TempDir(), "steps.json")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatalf("write the steps file: %v", err)
		}

		checkRefusedFile(t, path)
	})
}

// checkRefusedFile checks that the command refuses the file with its code.
func checkRefusedFile(t *testing.T, path string) {
	t.Helper()

	var stdout, stderr bytes.Buffer

	err := jobStepsValidate(t.Context(), []string{path}, &stdout, &stderr)
	if err == nil {
		t.Fatal("jobStepsValidate = nil error, want a refusal")
	}

	if !strings.HasPrefix(err.Error(), stepInvalidCode) {
		t.Fatalf("jobStepsValidate = %v, want the code %q", err, stepInvalidCode)
	}

	var coder exitCoder
	if !errors.As(err, &coder) || coder.ExitCode() != stepInvalidExit {
		t.Fatalf("jobStepsValidate = %v, want the exit code %d", err, stepInvalidExit)
	}
}

// TestJobStepsValidateRefusesTwoArguments checks that the command takes
// exactly one file.
func TestJobStepsValidateRefusesTwoArguments(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer

	err := jobStepsValidate(t.Context(), []string{"one.json", "two.json"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("jobStepsValidate = nil error, want a usage refusal")
	}

	var coder exitCoder
	if !errors.As(err, &coder) || coder.ExitCode() != stepInvalidExit {
		t.Fatalf("jobStepsValidate = %v, want the exit code %d", err, stepInvalidExit)
	}

	if !strings.Contains(err.Error(), "job steps validate <file>") {
		t.Fatalf("jobStepsValidate = %v, want the usage text", err)
	}
}

// TestJobStepsValidateRefusesAWrongShape sends a JSON value that is not an
// array of steps. Each case must fail with the code and the exit code, and
// the text must name the shape and must not name a Go type.
func TestJobStepsValidateRefusesAWrongShape(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		body string
	}{
		{"an object", `{"name":"plan","args":["tofu"]}`},
		{"a string", `"plan"`},
		{"a number", `7`},
		{"null", `null`},
		{"a step that is a number", `[7]`},
		{"a name that is a number", `[{"name":7,"args":["tofu"]}]`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "steps.json")
			if err := os.WriteFile(path, []byte(tt.body), 0o600); err != nil {
				t.Fatal(err)
			}

			checkWrongShapeRefused(t, path)
		})
	}
}

// checkWrongShapeRefused checks the code, the exit code and the text of the
// refusal of a file that is not an array of steps.
func checkWrongShapeRefused(t *testing.T, path string) {
	t.Helper()

	var stdout, stderr bytes.Buffer

	err := jobStepsValidate(t.Context(), []string{path}, &stdout, &stderr)
	if err == nil {
		t.Fatal("jobStepsValidate = nil error, want a refusal")
	}

	if !strings.HasPrefix(err.Error(), stepInvalidCode) {
		t.Fatalf("jobStepsValidate = %v, want the code %q", err, stepInvalidCode)
	}

	var coder exitCoder
	if !errors.As(err, &coder) || coder.ExitCode() != stepInvalidExit {
		t.Fatalf("jobStepsValidate = %v, want the exit code %d", err, stepInvalidExit)
	}

	for _, bad := range []string{"Go value", "main.", "[]", "unmarshal"} {
		if strings.Contains(strings.ReplaceAll(err.Error(), "JSON array", ""), bad) {
			t.Fatalf("jobStepsValidate = %v, the text names %q", err, bad)
		}
	}

	if !strings.Contains(err.Error(), "JSON array of steps") ||
		!strings.Contains(err.Error(), "job steps validate --help") {
		t.Fatalf("jobStepsValidate = %v, want the shape and the help command", err)
	}
}

// TestJobStepsValidateHelp checks that -h and --help print the usage and are
// not an error through the command table, and are not read as a file name.
func TestJobStepsValidateHelp(t *testing.T) {
	t.Parallel()

	for _, flagName := range []string{"--help", "-h"} {
		t.Run(flagName, func(t *testing.T) {
			t.Parallel()

			var stdout, stderr bytes.Buffer

			err := run(t.Context(), []string{"job", "steps", "validate", flagName}, &stdout, &stderr)
			if err != nil {
				t.Fatalf("run = %v, want nil (exit code 0)", err)
			}

			if !strings.Contains(stdout.String(), "usage: opendustpan job steps validate <file>") {
				t.Fatalf("stdout = %q, want the usage line", stdout.String())
			}
		})
	}
}

// jobStepsOf returns the steps as the server sees them in a settings write.
func jobStepsOf(steps []stepFile) []job.Step {
	out := make([]job.Step, len(steps))

	for i := range steps {
		out[i] = job.Step{
			Name: steps[i].Name, Role: job.RoleTool, Phase: job.PhaseApply, Args: steps[i].Args, Env: nil, Dir: "",
			Timeout: 0, AllowFailure: false, ChangesResources: false, Outputs: nil,
		}
	}

	return out
}
