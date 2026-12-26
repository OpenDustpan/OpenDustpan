package run

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// countWait is the longest time of the program that lists the resources.
const countWait = 5 * time.Minute

// maxCountOutput is the largest list of resources that the launcher reads, and
// maxResourceLine the longest address in it.
const (
	maxCountOutput  = 16 << 20
	maxResourceLine = 64 << 10
)

// tofuTool is the tool name of an OpenTofu unit in an assignment.
const tofuTool = "opentofu"

// errResourceList reports a list of resources that the launcher cannot read.
var errResourceList = errors.New("the list of the resources is not valid")

// listProgram returns the program that lists the resources in the state for the tool of
// the unit, or nil for a tool whose state the server can always read. It writes one
// address on each line, and no value of the state.
func listProgram(tool string) []string {
	if tool == tofuTool {
		return []string{"tofu", "state", "list"}
	}

	return nil
}

// stateAddress matches the address of one resource instance in the state. Its group is
// not empty for a data source. An index is a number or a quoted text, and a quoted text
// can hold any character of an address.
var stateAddress = regexp.MustCompile(
	`^(?:module\.` + addressName + addressIndex + `\.)*(data\.)?` + addressName + `\.` + addressName + addressIndex + `$`,
)

// The parts of an address.
const (
	addressName  = `[\p{L}_][\p{L}\p{N}_-]*`
	addressIndex = `(?:\[(?:[0-9]+|"(?:[^"\\]|\\.)*")\])?`
)

// countAddresses returns the number of managed resource instances in list, which has one
// address on each line. A data source does not count. A line that is no address makes the
// whole list not valid, so a message of the tool is never taken for an empty state.
func countAddresses(list io.Reader) (int64, error) {
	lines := bufio.NewScanner(list)
	lines.Buffer(nil, maxResourceLine)

	var n int64

	for lines.Scan() {
		m := stateAddress.FindSubmatch(lines.Bytes())
		if m == nil {
			return 0, errResourceList
		}

		if len(m[1]) == 0 {
			n++
		}
	}

	if err := lines.Err(); err != nil {
		return 0, fmt.Errorf("%w: %w", errResourceList, err)
	}

	return n, nil
}

// countAfter counts the resources in the state after the step that the server marked, for
// the report of the phase. step has the time that it has left as its timeout, and ran is
// its command. A count that fails does not fail the step: the launcher then
// reports no count, and the server decides without it. The function returns res, or the
// end of the list program when that program broke the sandbox.
func (r *phaseRun) countAfter(
	ctx context.Context, step *protocol.Step, ran *exec.Cmd, log launcher.Masker, res stepResult,
) stepResult {
	args := listProgram(r.sess.Assignment.Tool)
	if !step.CountResources || args == nil || res.reason != "" || res.exitCode != 0 || r.endReason() != "" {
		return res
	}

	n, listed, err := r.listResources(ctx, step, args, ran, log)
	if r.sandboxFailed() {
		return listed
	}

	if err != nil {
		r.note(log, fmt.Sprintf("the launcher did not count the resources in the state: %v", err))

		return res
	}

	r.note(log, fmt.Sprintf("the launcher counted %d managed resources in the state", n))
	r.resourcesLeft = &n

	return res
}

// listResources runs args as a part of step and counts the resources that it lists. The
// program gets the environment of the command ran, so that it can read the state with the
// credentials and the key of the step. Its output does not reach the log.
func (r *phaseRun) listResources(
	ctx context.Context, step *protocol.Step, args []string, ran *exec.Cmd, log launcher.Masker,
) (int64, stepResult, error) {
	none := stepResult{exitCode: 0, reason: ""}

	program := *step
	program.Args, program.Outputs, program.ChangesResources, program.CountResources = args, nil, false, false
	program.Timeout = min(step.Timeout, protocol.FromStd(countWait))

	// Zero would give the program the default timeout.
	if program.Timeout <= 0 {
		return 0, none, fmt.Errorf("%w: the step has no time left", errResourceList)
	}

	k, err := newKeptOutput(r.cfg.WorkDir)
	if err != nil {
		return 0, none, err
	}

	defer closeQuietly(k.file)

	k.limit = maxCountOutput

	r.note(log, fmt.Sprintf("runs %q, and does not show its output", args))

	cmd, err := r.command(&program)
	if err != nil {
		return 0, none, err
	}

	cmd.Env = slices.Clone(ran.Env)

	res := r.runOutput(ctx, &program, cmd, k, log)

	switch {
	case res.reason != "":
		return 0, res, fmt.Errorf("%w: %s", errResourceList, res.reason)
	case res.exitCode != 0:
		return 0, res, fmt.Errorf("%w: the program ended with exit code %d", errResourceList, res.exitCode)
	case k.full, k.large, !k.ended:
		return 0, res, fmt.Errorf("%w: the output is not complete", errResourceList)
	default:
	}

	n, err := countAddresses(io.NewSectionReader(k.file, 0, k.size))

	return n, res, err
}
