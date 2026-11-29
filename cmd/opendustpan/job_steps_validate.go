package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"opendustpan.org/opendustpan/internal/cli"
	"opendustpan.org/opendustpan/pkg/job"
	launcherrun "opendustpan.org/opendustpan/pkg/launcher/run"
)

// jobStepsInvalidExit is the exit code of a steps file that is not valid.
const jobStepsInvalidExit = 2

// maxStepsFileBytes is the largest steps file that the command reads.
const maxStepsFileBytes = 4 << 20

// errJobStepsUsage is the usage error of the command.
var errJobStepsUsage = errors.New(
	"job steps validate needs the path of a steps file: run opendustpan job steps validate <file>",
)

// jobStepsValidateError is one machine-readable refusal of a step.
type jobStepsValidateError struct {
	Step    string `json:"step"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type jobStepsValidateFile struct {
	Steps []jobStepInput `json:"steps"`
}

type jobStepInput struct {
	Name string   `json:"name"`
	Args []string `json:"args"`
}

func jobStepsValidateCommand() cli.Command {
	return cli.Command{
		Path:     []string{"job", "steps", "validate"},
		Synopsis: "Validate a local launcher steps file before a job is queued.",
		Settings: nil,
		Run:      runJobStepsValidate,
	}
}

// jobStepsInvalid returns the refusal of a file as a whole.
func jobStepsInvalid(message string) []jobStepsValidateError {
	return []jobStepsValidateError{{Step: "", Code: launcherrun.StepInvalidCode, Message: message}}
}

// readStepsFile reads and decodes the steps file at path. It makes no call to
// a server.
func readStepsFile(path string) ([]jobStepInput, []jobStepsValidateError) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, jobStepsInvalid("the steps file cannot be read")
	}

	f, err := root.Open(filepath.Base(path))
	if err != nil {
		// The read already failed; a failed close adds no information.
		if closeErr := root.Close(); closeErr != nil {
			return nil, jobStepsInvalid("the steps file cannot be read or closed")
		}

		return nil, jobStepsInvalid("the steps file cannot be read")
	}

	data, err := io.ReadAll(io.LimitReader(f, maxStepsFileBytes+1))
	closeErr := errors.Join(f.Close(), root.Close())

	if err != nil || closeErr != nil || len(data) > maxStepsFileBytes {
		return nil, jobStepsInvalid("the steps file cannot be read or is too large")
	}

	var file jobStepsValidateFile
	if err := json.Unmarshal(data, &file); err != nil {
		var list []jobStepInput
		if err := json.Unmarshal(data, &list); err != nil {
			return nil, jobStepsInvalid("the steps file is not valid JSON")
		}

		file.Steps = list
	}

	if len(file.Steps) == 0 {
		return nil, jobStepsInvalid("the steps file has no steps")
	}

	return file.Steps, nil
}

// checkSteps checks the name and the argument list of each step. It checks
// the name as the file gives it, with no trim and no default, because the
// launcher refuses each name that job.ValidStepName refuses.
func checkSteps(steps []jobStepInput) []jobStepsValidateError {
	var errs []jobStepsValidateError

	for _, st := range steps {
		if !job.ValidStepName(st.Name) {
			errs = append(errs, jobStepsValidateError{
				Step: st.Name, Code: launcherrun.StepInvalidCode, Message: "the step name is not valid",
			})

			continue
		}

		if err := launcherrun.CheckStepArgs(st.Args); err != nil {
			msg := strings.TrimPrefix(err.Error(), launcherrun.ErrStepRefused.Error()+": ")
			errs = append(errs, jobStepsValidateError{Step: st.Name, Code: launcherrun.StepInvalidCode, Message: msg})
		}
	}

	return errs
}

func runJobStepsValidate(_ context.Context, args []string, stdout, _ io.Writer) error {
	if len(args) != 1 {
		return errJobStepsUsage
	}

	steps, errs := readStepsFile(filepath.Clean(args[0]))
	if errs == nil {
		errs = checkSteps(steps)
	}

	if len(errs) > 0 {
		return writeJobStepsValidateErrors(stdout, errs)
	}

	result := fmt.Sprintf("%d steps are valid\n", len(steps))
	if len(steps) == 1 {
		result = "1 step is valid\n"
	}

	if _, err := io.WriteString(stdout, result); err != nil {
		return fmt.Errorf("write result: %w", err)
	}

	return nil
}

type jobStepsValidateExitError struct {
	code int
}

func (e jobStepsValidateExitError) Error() string { return "invalid steps" }

func writeJobStepsValidateErrors(w io.Writer, errs []jobStepsValidateError) error {
	enc := json.NewEncoder(w)

	for _, e := range errs {
		if err := enc.Encode(e); err != nil {
			return fmt.Errorf("write result: %w", err)
		}
	}

	return jobStepsValidateExitError{code: jobStepsInvalidExit}
}
