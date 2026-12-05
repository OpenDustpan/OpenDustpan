package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/job"
)

// stepInvalidCode is the code of a steps file that the command refuses.
const stepInvalidCode = "launcher.step-invalid"

// stepInvalidExit is the exit code of a refused steps file.
const stepInvalidExit = 2

const (
	// jsonEscapeBytes is the most bytes that JSON writes for one byte of a
	// string, as in "\u001f".
	jsonEscapeBytes = 6
	// stepFileOverhead is the most JSON text of one step around its name and
	// its arguments: the two keys, the brackets, the quotes, the commas and
	// a share of the whitespace.
	stepFileOverhead = 32
)

// stepsFileLimit is the largest steps file that the command reads. The
// arguments of all steps hold at most job.MaxArgsBytes bytes, and JSON writes
// one byte as up to six bytes. Each step adds its longest name, a quote and
// a comma for each argument, and the keys that hold them.
const stepsFileLimit = jsonEscapeBytes*job.MaxArgsBytes +
	job.MaxSteps*(job.MaxStepName+3*job.MaxArgs+stepFileOverhead)

// stepFile is one step of a validate file: its name and its arguments only.
type stepFile struct {
	Name string   `json:"name"`
	Args []string `json:"args"`
}

// stepInvalidError reports a steps file that the command refuses.
type stepInvalidError struct {
	text string
}

// Error returns the code and the text of the refusal.
func (e *stepInvalidError) Error() string {
	return stepInvalidCode + ": " + e.text
}

// ExitCode returns the exit code of the refusal.
func (e *stepInvalidError) ExitCode() int {
	return stepInvalidExit
}

// jobStepsValidateCommand returns the command row of
// "opendustpan job steps validate".
func jobStepsValidateCommand(run cli.RunFunc) cli.Command {
	return cli.Command{
		Path:     []string{"job", "steps", "validate"},
		Synopsis: "Check a local steps file with the rules that the server applies.",
		Settings: nil,
		Run:      run,
	}
}

// jobStepsValidate checks a local steps file. It calls no server.
func jobStepsValidate(_ context.Context, args []string, stdout, _ io.Writer) error {
	if len(args) != 1 {
		return &stepInvalidError{text: "usage: opendustpan job steps validate <file>"}
	}

	raw, err := readStepsFile(args[0])
	if err != nil {
		return err
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	var steps []stepFile
	if err = dec.Decode(&steps); err != nil {
		return &stepInvalidError{text: fmt.Sprintf("parse %q: %v", args[0], err)}
	}

	var extra any
	if err = dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return &stepInvalidError{text: fmt.Sprintf("parse %q: the file holds more than one value", args[0])}
	}

	checked := make([]job.Step, len(steps))
	for i := range steps {
		checked[i] = job.Step{
			Name: steps[i].Name, Role: job.RoleTool, Phase: job.PhaseApply, Args: steps[i].Args, Env: nil, Dir: "",
			Timeout: 0, AllowFailure: false, ChangesResources: false, Outputs: nil,
		}
	}

	if refused := refuseSteps(checked); refused != nil {
		return refused
	}

	if _, err = fmt.Fprintf(stdout, "%d steps\n", len(checked)); err != nil {
		return fmt.Errorf("write the step count: %w", err)
	}

	return nil
}

// readStepsFile reads the steps file at path. It refuses a file that is
// larger than stepsFileLimit before it reads the bytes, so that the command
// never holds a hostile file of any size in memory.
func readStepsFile(path string) ([]byte, error) {
	// The operator names the file, and the command only reads it. An os root
	// on the directory holds the name inside it, so a path that leads out of
	// the directory fails closed.
	dir := os.DirFS(filepath.Dir(path))
	name := filepath.Base(path)

	file, err := dir.Open(name)
	if err != nil {
		return nil, &stepInvalidError{text: fmt.Sprintf("read %q: %v", path, err)}
	}

	// The reader stops at the limit, so a file of any size holds at most
	// stepsFileLimit+1 bytes in memory and a file that grows during the read
	// stops at the same bound.
	// Defense in depth: the length check below is the refusal that a test
	// proves; this reader stays so that a file of any size holds at most
	// stepsFileLimit+1 bytes in memory, also when it grows during the read.
	raw, err := io.ReadAll(io.LimitReader(file, stepsFileLimit+1))
	closeErr := file.Close()

	if err != nil {
		return nil, &stepInvalidError{text: fmt.Sprintf("read %q: %v", path, err)}
	}

	if closeErr != nil {
		return nil, &stepInvalidError{text: fmt.Sprintf("read %q: %v", path, closeErr)}
	}

	if len(raw) > stepsFileLimit {
		return nil, &stepInvalidError{
			text: fmt.Sprintf("read %q: the file holds more than %d bytes", path, stepsFileLimit),
		}
	}

	return raw, nil
}

// refuseSteps returns one machine-readable error for each bad step. A rule
// across steps has no single step, so it comes first and alone, as the
// step-list check of the job package gives it: the command prints the same
// text as the server for a duplicate name and a bad argument in the same
// file. A bad name is a per-step refusal, and the loop gives one error for
// each bad step.
func refuseSteps(steps []job.Step) error {
	setErr := job.ValidateStepSet(steps)
	if setErr != nil && namesValid(steps) {
		return &stepInvalidError{text: setErr.Error()}
	}

	var refused []error

	for i := range steps {
		if err := job.ValidateStepName(steps[i].Name); err != nil {
			refused = append(refused, &stepInvalidError{
				text: fmt.Sprintf("step %d %q: %v", i, steps[i].Name, err),
			})

			continue
		}

		if err := job.ValidateStepArgs(steps[i].Args); err != nil {
			refused = append(refused, &stepInvalidError{
				text: fmt.Sprintf("step %d %q: %v", i, steps[i].Name, err),
			})
		}
	}

	if len(refused) == 0 {
		return nil
	}

	return errors.Join(refused...)
}

// namesValid reports whether every step passes the name rule. When they do,
// a failed set rule is the count, the unique name or the total bytes, and no
// step owns that error.
func namesValid(steps []job.Step) bool {
	for i := range steps {
		if job.ValidateStepName(steps[i].Name) != nil {
			return false
		}
	}

	return true
}
