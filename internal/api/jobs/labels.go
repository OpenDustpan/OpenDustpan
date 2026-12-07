package jobs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"opendustpan.org/opendustpan/pkg/job"
)

// labelWaitResponse tells why a job waits for a runner: no runner of its pool
// reports some of its required labels.
type labelWaitResponse struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

// labelWaitStateQueued is the state of a job that waits for a runner with its
// labels.
const labelWaitStateQueued = "queued"

// fillMissingLabels sets the missing labels of out, and the wait that names
// them, for a queued or dispatched job j with required labels: each label that
// no runner of the pool of j reports. It reads the runners of the pool only
// when j waits for a claim and requires a label. A server with no lister of
// runners fills nothing. It returns the error of the list, and then fills
// nothing.
func (h *Handler) fillMissingLabels(ctx context.Context, j *job.Job, out *jobResponse) error {
	required := j.Spec.RequiredLabels()
	if len(required) == 0 || h.runners == nil || (j.State != job.StateQueued && j.State != job.StateDispatched) {
		return nil
	}

	runners, err := h.runners.Runners(ctx, j.Spec.Pool)
	if err != nil {
		return fmt.Errorf("runners of pool %s of job %s: %w", j.Spec.Pool, j.ID, err)
	}

	ns := j.Spec.Unit.Namespace()
	reported := make([]map[string]string, 0, len(runners))

	for i := range runners {
		// Defense in depth: the store lists the runners of one pool. This
		// check stays so that a runner of another pool or of another
		// namespace never shows its labels in the answer of this job, and
		// never hides a label that the pool of the job lacks.
		if runners[i].Pool != j.Spec.Pool || runners[i].Namespace != ns {
			continue
		}

		reported = append(reported, runners[i].Labels)
	}

	missing := j.Spec.MissingLabels(reported)
	if len(missing) == 0 {
		return nil
	}

	out.MissingLabels = missing
	out.LabelWait = &labelWaitResponse{
		State:  labelWaitStateQueued,
		Reason: "job stays queued; no runner reports labels " + formatLabels(missing),
	}

	return nil
}

// formatLabels returns labels as key=value pairs in the order of the keys,
// joined with ", ".
func formatLabels(labels map[string]string) string {
	pairs := make([]string, 0, len(labels))
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		pairs = append(pairs, k+"="+labels[k])
	}

	return strings.Join(pairs, ", ")
}
