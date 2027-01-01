package run

import (
	"context"
	"errors"
	"fmt"
	"io"

	"opendustpan.org/opendustpan/pkg/job"
)

// MaxMarkedPlan is the size of the largest readable plan with the marks of the
// secrets of the profiles, in bytes. The server shows no larger plan.
const MaxMarkedPlan int64 = 64 << 20

// ErrPlanLimit is the error of a PlanMarker for a readable plan that is above
// MaxMarkedPlan, or that holds an address that is too long.
var ErrPlanLimit = errors.New("the readable plan is above a limit")

// ErrPlanTool is the error of a PlanMarker for a tool whose readable plan it does not
// know.
var ErrPlanTool = errors.New("the launcher cannot mark a plan of this tool")

// PlanMarker reads the readable plan of tool from display, and returns it with a
// sensitive mark on each value that contains one of texts. It returns ErrPlanLimit for
// a plan above a limit, ErrPlanTool for a tool that it does not know, and another error for a plan that it cannot read.
// No error
// holds a part of the plan.
type PlanMarker func(ctx context.Context, tool string, display io.Reader, texts [][]byte) ([]byte, error)

// markDisplay puts a mark on the secrets of the profiles in the readable plan, before
// the launcher hashes and uploads it. A person who reads the plan summary then sees that
// the value changes, and not the value. It uses the same texts as the log of the steps.
// It refuses a readable plan that it cannot mark.
func (r *phaseRun) markDisplay(ctx context.Context, kept keptOutputs) error {
	const kind = string(job.OutputPlanDisplay)

	if r.countOutputs(kind) == 0 {
		return nil
	}

	if len(r.profileMasks) == 0 {
		if r.masksLost {
			return refusePlanf("the launcher restarted after a step with a profile, so it cannot hide the secrets of " +
				"the profile in the readable plan; start a new job")
		}

		return nil
	}

	k := kept[kind]
	if k == nil {
		return refusePlanf("the job has a profile with secrets, and output %q is a file, so the launcher cannot hide "+
			"the secrets in it; remove the output %q from the steps of the workspace", kind, kind)
	}

	marked, err := r.markedPlan(ctx, k)

	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("mark the readable plan: %w", ctx.Err())
	case errors.Is(err, ErrPlanLimit):
		return refusePlanf("the launcher cannot hide the secrets of the profile in output %q: it has more than 64 MiB "+
			"with their marks, or an address that is too long; put fewer resources in one workspace", kind)
	case errors.Is(err, ErrPlanTool):
		return refusePlanf("the launcher cannot hide the secrets of the profile in output %q of this tool; remove the "+
			"output from the steps", kind)
	case err != nil:
		return refusePlanf("the launcher cannot hide the secrets of the profile in output %q: it is not a plan of "+
			"\"tofu show -json\"; make it with that program, or remove the output from the steps", kind)
	default:
	}

	out, err := newKeptOutput(r.cfg.WorkDir)
	if err != nil {
		return err
	}

	// The file with the secrets in plain text goes away before the upload starts.
	closeQuietly(k.file)
	kept[kind] = out

	if _, err := out.Write(marked); err != nil {
		return err
	}

	out.size, out.ended = int64(len(marked)), true

	return nil
}

// errEmptyPlan reports an empty result of a PlanMarker.
var errEmptyPlan = errors.New("the plan with the marks is empty")

// markedPlan returns the content of k with the marks.
func (r *phaseRun) markedPlan(ctx context.Context, k *keptOutput) ([]byte, error) {
	if r.cfg.MarkPlan == nil {
		return nil, ErrPlanTool
	}

	// Defense in depth: the marker refuses a large plan too. This check stays so that no
	// marker reads a plan that the server cannot show.
	if k.size > MaxMarkedPlan {
		return nil, ErrPlanLimit
	}

	marked, err := r.cfg.MarkPlan(
		ctx,
		r.sess.Assignment.Tool,
		io.NewSectionReader(k.file, 0, k.size),
		r.profileMasks,
	)
	if err != nil {
		return nil, fmt.Errorf("mark the plan: %w", err)
	}

	if len(marked) == 0 {
		return nil, errEmptyPlan
	}

	return marked, nil
}
