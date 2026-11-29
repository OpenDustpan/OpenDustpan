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

func runJobStepsValidate(_ context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) != 1 {
		return fmt.Errorf("job steps validate needs the path of a steps file: run opendustpan job steps validate <file>")
	}

	path := args[0]
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return writeJobStepsValidateErrors(stdout, []jobStepsValidateError{{
			Step:    "",
			Code:    run.StepInvalidCode,
			Message: err.Error(),
		}})
	}

	var file jobStepsValidateFile
	if err := json.Unmarshal(data, &file); err != nil {
		var list []jobStepInput
		if err2 := json.Unmarshal(data, &list); err2 != nil {
			return writeJobStepsValidateErrors(stdout, []jobStepsValidateError{{
				Step:    "",
				Code:    run.StepInvalidCode,
				Message: "the steps file is not valid JSON",
			}})
		}
		file.Steps = list
	}

	if len(file.Steps) == 0 {
		return writeJobStepsValidateErrors(stdout, []jobStepsValidateError{{
			Step:    "",
			Code:    run.StepInvalidCode,
			Message: "the steps file has no steps",
		}})
	}

	var errs []jobStepsValidateError
	for i, st := range file.Steps {
		name := strings.TrimSpace(st.Name)
		if name == "" {
			name = fmt.Sprintf("step-%d", i+1)
		}
		if err := run.CheckStepArgs(st.Args); err != nil {
			msg := err.Error()
			msg = strings.TrimPrefix(msg, "the launcher does not start the step: ")
			msg = strings.TrimPrefix(msg, run.StepInvalidCode+": ")
			errs = append(errs, jobStepsValidateError{Step: name, Code: run.StepInvalidCode, Message: msg})
			continue
		}
		if !job.ValidStepName(name) {
			errs = append(errs, jobStepsValidateError{Step: name, Code: run.StepInvalidCode, Message: "the step name is not valid"})
		}
	}

	if len(errs) > 0 {
		return writeJobStepsValidateErrors(stdout, errs)
	}

	if _, err := fmt.Fprintf(stdout, "%d steps are valid\n", len(file.Steps)); err != nil {
		return fmt.Errorf("write result: %w", err)
	}

	_ = stderr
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
			return err
		}
	}
	return jobStepsValidateExitError{code: 2}
}

var errJobStepsValidate = errors.New("job steps validate failed")
