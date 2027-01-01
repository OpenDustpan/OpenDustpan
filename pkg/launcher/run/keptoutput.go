package run

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/launcher"
	"opendustpan.org/opendustpan/pkg/runner/protocol"
)

// keptOutput is the standard output of a program that the launcher keeps for an
// upload. It can hold secret values in plain text, so it never reaches a log.
type keptOutput struct {
	// file has mode 0600 and no name, so no later step can open it by a path
	// and nothing stays on the disk after the launcher ends.
	file *os.File
	// limit is the largest size.
	limit int64
	size  int64
	// ended is true after the launcher read the end of the output. Without it,
	// the file can hold only the start of the output.
	ended bool
	// large is true for an output above the limit.
	large bool
	// full is true after a write to the file failed, for example on a full disk.
	full bool
}

// Write writes a part of the output to the file, and records a failure.
func (k *keptOutput) Write(p []byte) (int, error) {
	n, err := k.file.Write(p)
	if err != nil {
		k.full = true

		return n, fmt.Errorf("%w: %w", ErrPlanFile, err)
	}

	return n, nil
}

// keptOutputs holds the kept outputs of a phase by their kind.
type keptOutputs map[string]*keptOutput

// close closes the files, and so deletes their content.
func (k keptOutputs) close() {
	for _, o := range k {
		closeQuietly(o.file)
	}
}

// newKeptOutput makes the file of an output in dir.
func newKeptOutput(dir string) (*keptOutput, error) {
	// CreateTemp makes the file with mode 0600.
	f, err := os.CreateTemp(dir, "output-*")
	if err != nil {
		return nil, fmt.Errorf("%w: create: %w", ErrPlanFile, err)
	}

	if err = os.Remove(f.Name()); err != nil {
		closeQuietly(f)

		return nil, fmt.Errorf("%w: remove the name: %w", ErrPlanFile, err)
	}

	return &keptOutput{file: f, limit: job.MaxPlanPart, size: 0, ended: false, large: false, full: false}, nil
}

// readFrom writes the output from src to the file until its end. Above the
// limit, and after a write that failed, it reads on and drops the output, so that
// the program never waits on a full pipe. The caller reads the fields after the
// call returned.
func (k *keptOutput) readFrom(src io.Reader) error {
	n, err := io.Copy(k, io.LimitReader(src, k.limit))
	k.size = n

	rest, restErr := io.Copy(io.Discard, src)

	switch {
	case err != nil:
		return fmt.Errorf("keep the output of a program: %w", err)
	case restErr != nil:
		return fmt.Errorf("%w: %w", ErrPlanFile, restErr)
	default:
	}

	k.large = rest > 0
	k.ended = true

	return nil
}

// validOutputProgram reports whether the program of the output o is one that the
// launcher runs. Only the readable plan can come from a program.
//
// Defense in depth: the server checks the output when it stores the job, and
// command checks the arguments again before the start. This check stays so that
// a hostile assignment never makes the launcher run a program for another
// output, or for an output that also names a file.
func validOutputProgram(o protocol.Output) bool {
	return !o.StandardOutput && o.Kind == string(job.OutputPlanDisplay) && o.Path == "" &&
		job.ValidateStepArgs(o.Args) == nil
}

// keepOutputs runs the program of each output of the phase that has one, and
// keeps its standard output. last is the step that just ended, with the time that
// it has left as its timeout. The caller closes
// the outputs, also after an error.
func (r *phaseRun) keepOutputs(ctx context.Context, last *protocol.Step, log launcher.Masker) (keptOutputs, error) {
	kept := keptOutputs{}

	for i := range r.sess.Assignment.Steps {
		s := &r.sess.Assignment.Steps[i]

		for _, o := range s.Outputs {
			if len(o.Args) == 0 {
				continue
			}

			program := outputProgram(s, last, o)
			if err := r.keepProgram(ctx, &program, o, kept, log); err != nil {
				return kept, err
			}
		}
	}

	return kept, nil
}

// keepProgram checks the output o, and runs program for it. It adds the output to kept before the program starts.
//
// Defense in depth: checkOutputs refuses a hostile output before its step starts;
// the check here stays because a step that a launcher before this one ran never
// came to checkOutputs of this launcher.
func (r *phaseRun) keepProgram(
	ctx context.Context, program *protocol.Step, o protocol.Output, kept keptOutputs, log launcher.Masker,
) error {
	if r.sess.Assignment.CheckStepDisplay(program) != nil || !validOutputProgram(o) || r.countOutputs(o.Kind) != 1 {
		return refusePlanf("the program of output %q is not valid", o.Kind)
	}

	// Zero would give the program the default timeout.
	if program.Timeout <= 0 {
		return refusePlanf("the step has no time left for the program of output %q", o.Kind)
	}

	if err := r.dropCredentials(); err != nil {
		return err
	}

	k, err := newKeptOutput(r.cfg.WorkDir)
	if err != nil {
		return err
	}

	kept[o.Kind] = k

	return r.keepOutput(ctx, program, o.Kind, k, log)
}

// outputProgram returns the step that runs the program of the output o of step.
// The program runs as a part of the last step: the local state and the variables
// name that step, and it has the time that this step has left. It changes no
// resource and has no output, and it has the directory and the variables of the
// step that declares the output.
func outputProgram(step, last *protocol.Step, o protocol.Output) protocol.Step {
	program := *step
	program.Name, program.Args, program.Timeout = last.Name, o.Args, last.Timeout
	program.Outputs, program.ChangesResources = nil, false

	return program
}

// dropCredentials removes the directory of the step that just ended, with its
// credential files, before a program of an output starts. The program gets no
// credentials. A step that moved its files to another place in the step root is
// refused. The program gets a new directory with no file, which endStepDir
// removes.
func (r *phaseRun) dropCredentials() error {
	if r.stepDirPath == "" {
		return nil
	}

	name := filepath.Base(r.stepDirPath)

	err := r.removeStepDir(name)
	if err == nil {
		err = r.makeStepDir(name)
	}

	if err != nil {
		r.setSandboxErr(err)

		return refusePlanf("%s", sandboxReason(err))
	}

	return nil
}

// keepOutput runs program and keeps its standard output in k. The program gets
// no credentials: the launcher starts no helper for it.
func (r *phaseRun) keepOutput(
	ctx context.Context, program *protocol.Step, kind string, k *keptOutput, log launcher.Masker,
) error {
	r.note(log, fmt.Sprintf("runs %q for output %s, and does not show its output", program.Args, kind))

	cmd, err := r.command(program)
	if err != nil {
		r.logRefusal(ctx, r.refuse(ctx, program.Name, err.Error()))

		return refusePlanf("the program of output %q did not start: %s", kind, err.Error())
	}

	res := r.runOutput(ctx, program, cmd, k, log)
	ended := r.endReason()

	switch {
	case ended != "":
		return refusePlanf("%s", ended)
	case res.reason != "":
		return refusePlanf("the program of output %q failed: %s", kind, strings.TrimSuffix(res.reason, "."))
	case res.exitCode != 0:
		return refusePlanf("the program of output %q ended with exit code %d", kind, res.exitCode)
	default:
		return k.check(kind)
	}
}

// runOutput checks the user of cmd and runs it as program.
func (r *phaseRun) runOutput(
	ctx context.Context, program *protocol.Step, cmd *exec.Cmd, k *keptOutput, log launcher.Masker,
) stepResult {
	if res, refused := r.refuseCredential(ctx, program.Name, cmd, log); refused {
		return res
	}

	res, _ := r.execStarted(ctx, program, cmd, log, k)

	return res
}

// check refuses an output that is not complete, too large or empty.
func (k *keptOutput) check(kind string) error {
	switch {
	case k.full:
		return refusePlanf("the launcher could not write output %q to its work directory", kind)
	case !k.ended:
		return refusePlanf("the launcher did not read the complete output %q", kind)
	case k.large:
		return refusePlanf("output %q has more than %d bytes", kind, k.limit)
	case k.size == 0:
		return refusePlanf("the program of output %q wrote nothing", kind)
	default:
		return nil
	}
}
