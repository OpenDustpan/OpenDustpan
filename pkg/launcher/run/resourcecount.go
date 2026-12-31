//nolint:exhaustruct_v5 // Optional fields keep their zero values.
package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
	"opendustpan.org/opendustpan/pkg/workspace"
)

// countWait is the longest time of the program that lists the resources.
const countWait = 5 * time.Minute

// maxCountOutput is the largest state that the launcher reads for the count. It is the
// largest state that the server stores by default.
const maxCountOutput = workspace.DefaultMaxStateBytes

// tofuTool is the tool name of an OpenTofu unit in an assignment.
const tofuTool = "opentofu"

// errResourceCount reports a state that the launcher cannot count.
var errResourceCount = errors.New("the state is not complete")

// stateProgram returns the program that writes the current state in plain text for the
// tool of the unit, or nil for a tool whose state the server can always read.
//
// The state names itself, and a list of addresses does not: a configuration that does
// not use the state of the unit gives an empty list too.
func stateProgram(tool string) []string {
	if tool == tofuTool {
		return []string{"tofu", "state", "pull"}
	}

	return nil
}

// countAfter counts the resources in the state after the step that the server marked, for
// the report of the phase. step has the time that it has left as its timeout, and ran is
// its command. A program that ends with an error, passes its time or writes no state does
// not fail the step: the launcher then reports no count, and the server decides without
// it. Each other end fails the step, as for the step itself: the launcher could not prove
// that the program and its processes ended, or the phase must end.
func (r *phaseRun) countAfter(
	ctx context.Context, step *protocol.Step, ran *exec.Cmd, log launcher.Masker, res stepResult,
) stepResult {
	args := stateProgram(r.sess.Assignment.Tool)
	if !step.CountResources || args == nil || res.reason != "" || res.exitCode != 0 || r.endReason() != "" {
		return res
	}

	left, read, err := r.countResources(ctx, step, args, ran, log)
	if read.reason != "" && (!strings.HasPrefix(read.reason, timeoutReason) || r.sweepFailed()) {
		return read
	}

	if err != nil {
		r.note(log, fmt.Sprintf("the launcher did not count the resources in the state: %v", err))

		return res
	}

	r.note(log, fmt.Sprintf("the launcher counted %d managed resources in the state", *left.Count))
	r.resourcesLeft = left

	return res
}

// countResources runs args as a part of step and counts the resources in the state that it
// writes. The program gets the environment of the command ran, so that it can read the
// state with the credentials and the key of the step. The state can hold secret values in
// plain text, so it does not reach the log.
func (r *phaseRun) countResources(
	ctx context.Context, step *protocol.Step, args []string, ran *exec.Cmd, log launcher.Masker,
) (*protocol.ResourcesLeft, stepResult, error) {
	none := stepResult{exitCode: 0, reason: ""}

	program := *step
	program.Args, program.Outputs, program.ChangesResources, program.CountResources = args, nil, false, false
	program.Timeout = min(step.Timeout, protocol.FromStd(countWait))

	// Zero would give the program the default timeout.
	if program.Timeout <= 0 {
		return nil, none, fmt.Errorf("%w: the step has no time left", errResourceCount)
	}

	k, err := newKeptOutput(r.cfg.WorkDir)
	if err != nil {
		return nil, none, err
	}

	defer closeQuietly(k.file)

	k.limit = maxCountOutput

	r.note(log, fmt.Sprintf("runs %q, and does not show its output", args))

	cmd, err := r.command(&program)
	if err != nil {
		return nil, none, err
	}

	cmd.Env = slices.Clone(ran.Env)

	res := r.runOutput(ctx, &program, cmd, k, log)

	switch {
	case res.reason != "":
		return nil, res, fmt.Errorf("%w: %s", errResourceCount, res.reason)
	case res.exitCode != 0:
		return nil, res, fmt.Errorf("%w: the program ended with exit code %d", errResourceCount, res.exitCode)
	case k.full, k.large, !k.ended:
		return nil, res, fmt.Errorf("%w: the output is not complete", errResourceCount)
	default:
	}

	state, err := io.ReadAll(io.NewSectionReader(k.file, 0, k.size))
	if err != nil {
		return nil, res, fmt.Errorf("%w: %w", errResourceCount, err)
	}

	n, name, err := workspace.CountState(state)
	if err != nil {
		return nil, res, fmt.Errorf("count the resources: %w", err)
	}

	return &protocol.ResourcesLeft{Count: &n, State: name}, res, nil
}
