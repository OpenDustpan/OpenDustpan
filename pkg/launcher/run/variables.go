//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package run

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/launcher/session"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// runWithVariables gets the run variables of the job and runs its steps. With no
// variables that passed every check, no step starts.
func (r *phaseRun) runWithVariables(ctx context.Context) protocol.Finish {
	if !r.sess.Assignment.Variables {
		return r.runSteps(ctx)
	}

	vars, err := r.getVariables(ctx)
	if err != nil {
		if errors.Is(err, session.ErrClaimLost) {
			r.markLost()
		}

		r.log.WarnContext(ctx, "get the run variables", slog.Any("error", err))

		// A stop or a cancel can be the reason that the request ended.
		message := r.endReason()
		if message == "" {
			message = "run variables: " + oneLine(err.Error())
		}

		if !r.isLost() {
			r.inputFailure = message
		}

		return protocol.Finish{Succeeded: false, Message: message, ResourcesLeft: nil, LeaseLost: false}
	}

	r.variables = vars

	return r.runSteps(ctx)
}

// getVariables asks the server for the run variables and checks them. An error
// never holds a value.
func (r *phaseRun) getVariables(ctx context.Context) (*launcher.RunVariables, error) {
	var got protocol.RunVariables

	// A stop signal or a cancel ends the wait between two tries, and not the call
	// that runs.
	wait, end := r.interruptible(ctx)
	defer end()

	err := r.retryWithin(wait, func() error {
		answer, callErr := r.sess.Variables(ctx)
		got = answer

		return callErr
	})
	if err != nil {
		return nil, fmt.Errorf("ask for the run variables: %w", err)
	}

	// Fail closed: the assignment says that the job has variables, so a plan
	// without them would not be the plan that the person asked for.
	if len(got.Variables) == 0 {
		return nil, fmt.Errorf("%w: the server gave none", launcher.ErrRunVariable)
	}

	list := make([]launcher.RunVariable, 0, len(got.Variables))
	for _, v := range got.Variables {
		list = append(list, launcher.RunVariable{Name: v.Name, Value: v.Value})
	}

	// Defense in depth: the server checks the variables when the CLI sends them;
	// this check stays so that a value of a wrong server cannot change the file or
	// miss the masks.
	vars, err := launcher.NewRunVariables(list)
	if err != nil {
		return nil, fmt.Errorf("check the run variables: %w", err)
	}

	return vars, nil
}

// maskVariables hides the run variables in the log of a step. Each step of the
// job needs it, not only the plan step: a later step can print the plan, which
// holds the values.
func (r *phaseRun) maskVariables(log launcher.Masker) error {
	if r.variables == nil {
		return nil
	}

	for _, text := range r.variables.Texts() {
		if err := log.Add([]byte(text)); err != nil {
			return fmt.Errorf("mask the run variables: %w", err)
		}
	}

	return nil
}

// addVariables writes the run variables to a file in the directory of the step,
// on the memory volume, and adds the argument that names the file to cmd. The
// directory goes away after the step. It does nothing for a step that takes no
// run variables.
func (r *phaseRun) addVariables(step *protocol.Step, cmd *exec.Cmd) error {
	if r.variables == nil || !takesVariables(&r.sess.Assignment, step) {
		return nil
	}

	sDir := r.stepDirPath
	if !filepath.IsAbs(sDir) {
		return fmt.Errorf("%w: the step has no directory", ErrStepRefused)
	}

	const name = launcher.FileRunVariables
	if err := r.identity.writeStepFile(sDir, stepDirItself, name, bytes.NewReader(r.variables.File())); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}

	// Defense in depth: the child that writes the file checks it too; this check
	// stays so that a swap after the write cannot give the step a file of another
	// user.
	if err := r.identity.checkStepFile(sDir, stepDirItself, name); err != nil {
		return fmt.Errorf("check %s: %w", name, err)
	}

	cmd.Args = slices.Insert(cmd.Args, argOfPlan(cmd.Args)+1, "-var-file="+filepath.Join(sDir, name))

	return nil
}

// takesVariables reports whether step gets the run variables: a tool step of the
// plan phase of an OpenTofu job that runs tofu plan.
//
// Defense in depth: unsupported refuses run variables outside a plan phase; the
// check of the phase stays so that a new caller cannot give them to an apply.
func takesVariables(a *protocol.Assignment, step *protocol.Step) bool {
	return a.Phase == string(job.PhasePlan) && launcher.Tool(a.Tool) == launcher.ToolOpenTofu &&
		step.Role == string(job.RoleTool) && argOfPlan(step.Args) > 0
}

// argOfPlan returns the index of the word plan in the argument list of tofu plan,
// or 0 for any other list. Only global options, such as -chdir=DIR, can be before
// it.
func argOfPlan(args []string) int {
	if len(args) == 0 || filepath.Base(args[0]) != "tofu" {
		return 0
	}

	for i, arg := range args[1:] {
		if arg == "plan" {
			return i + 1
		}

		if !strings.HasPrefix(arg, "-") {
			return 0
		}
	}

	return 0
}
