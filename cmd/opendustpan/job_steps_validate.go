package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/job"
)

// stepInvalidCode is the code of a steps file that the command refuses.
const stepInvalidCode = "launcher.step-invalid"

// stepInvalidExit is the exit code of a refused steps file.
const stepInvalidExit = 2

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

	raw, err := fs.ReadFile(os.DirFS(filepath.Dir(args[0])), filepath.Base(args[0]))
	if err != nil {
		return &stepInvalidError{text: fmt.Sprintf("read %q: %v", args[0], err)}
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

// refuseSteps returns one machine-readable error for each bad step. A rule
// across steps has no single step, so it gives one error after the per-step
// ones.
func refuseSteps(steps []job.Step) error {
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
		if err := job.ValidateStepSet(steps); err != nil {
			refused = append(refused, &stepInvalidError{text: err.Error()})
		}
	}

	if len(refused) == 0 {
		return nil
	}

	return errors.Join(refused...)
}
