package job

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// dispatchNowTimeout bounds the dispatch that follows an approval, so that a slow
// store does not hold the answer of the approval.
const dispatchNowTimeout = 10 * time.Second

// DispatchQueued tries the dispatch of the job id without waiting for the next run
// of the reconcile. It uses the same code as such a run: the recheck of the
// defaults, the gates, the freeze, the grant of the principal of the reconcile and
// the audit entry. It does nothing for a job that is not queued. A refused dispatch
// leaves the job as a run leaves it, and is no error.
func (r *Reconciler) DispatchQueued(ctx context.Context, id ID) error {
	j, err := r.cfg.Store.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("read the job to dispatch: %w", err)
	}

	if j.State != StateQueued {
		return nil
	}

	run := r.newRun()

	return run.dispatchJob(ctx, &j)
}

// dispatchNow dispatches the job id when ev, the event of a stored verdict, opened
// its last gate. The approval is stored already, so an error goes to the log and
// not to the caller: the next run of the reconcile tries again. The end of the
// request does not stop the dispatch.
func (s *service) dispatchNow(ctx context.Context, ev Event, id ID) {
	if ev != EventApproved || s.dispatchQueued == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dispatchNowTimeout)
	defer cancel()

	if err := s.dispatchQueued(ctx, id); err != nil {
		s.log.WarnContext(ctx, "the job did not dispatch at its approval; the next reconcile tries again",
			slog.String("job", string(id)), slog.String("error", err.Error()))
	}
}
