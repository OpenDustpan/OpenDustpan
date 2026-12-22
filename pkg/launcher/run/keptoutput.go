package run

import (
	"context"
	"fmt"
	"io"
	"os"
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

	return &keptOutput{file: f, limit: job.MaxPlanPart, size: 0, ended: false, large: false}, nil
}

// readFrom writes the output from src to the file until its end. Above the
// limit it reads on and drops the output, so that the program never waits on a
// full pipe. The caller reads the fields after the call returned.
func (k *keptOutput) readFrom(src io.Reader) error {
	n, err := io.Copy(k.file, io.LimitReader(src, k.limit))
	k.size = n

	if err != nil {
		return fmt.Errorf("%w: %w", ErrPlanFile, err)
	}

	rest, err := io.Copy(io.Discard, src)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPlanFile, err)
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
	return o.Kind == string(job.OutputPlanDisplay) && o.Path == "" && job.ValidateStepArgs(o.Args) == nil
}

// keepOutputs runs the program of each output of the phase that has one, and
// keeps its standard output. last is the step that just ended. The caller closes
// the outputs, also after an error.
func (r *phaseRun) keepOutputs(ctx context.Context, last *protocol.Step, log launcher.Masker) (keptOutputs, error) {
	kept := keptOutputs{}

	for i := range r.sess.Assignment.Steps {
		s := &r.sess.Assignment.Steps[i]

		for _, o := range s.Outputs {
			if len(o.Args) == 0 {
				continue
			}

			k, err := newKeptOutput(r.cfg.WorkDir)
			if err != nil {
				return kept, err
			}

			kept[o.Kind] = k

			// The program runs as a part of the last step: the local state and
			// the variables name that step. It changes no resource, and it has the
			// directory, the variables and the timeout of the step that declares
			// the output.
			program := *s
			program.Name, program.Args = last.Name, o.Args
			program.Outputs, program.ChangesResources = nil, false

			if err := r.keepOutput(ctx, &program, o.Kind, k, log); err != nil {
				return kept, err
			}
		}
	}

	return kept, nil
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

	res, refused := r.refuseCredential(ctx, program.Name, cmd, log)
	if !refused {
		res = r.execStarted(ctx, program, cmd, log, k)
	}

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

// check refuses an output that is not complete, too large or empty.
func (k *keptOutput) check(kind string) error {
	switch {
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
