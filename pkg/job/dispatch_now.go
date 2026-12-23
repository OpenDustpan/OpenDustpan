package job

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
)

// causeLastGate is the cause in the audit entries of a dispatch at an approval.
const causeLastGate = "an approval or confirmation opened the last gate"

// DispatchQueued tries the dispatch of the job id without waiting for the next run
// of the reconcile. It uses the same code as such a run: the recheck of the
// defaults, the gates, the freeze, the grant of the principal of the reconcile and
// the audit entry. It does nothing for a job that is not queued. A refused dispatch
// leaves the job as a run leaves it, and is no error. Each audit entry that
// it writes says that an approval or a confirmation caused it, and names that one.
func (r *Reconciler) DispatchQueued(ctx context.Context, id ID) error {
	j, err := r.cfg.Store.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("read the job to dispatch: %w", err)
	}

	if j.State != StateQueued {
		return nil
	}

	run := r.newRun()
	run.cause = causeLastGate

	return run.dispatchJob(ctx, &j)
}

// joinCause returns the reason why with cause at its end. It cuts why to the limit of
// an audit reason, so that a long text in why never makes the entry invalid.
func joinCause(why, cause string) string {
	end := "; " + cause
	if r := []rune(why); len(r) > audit.MaxReasonLen-len(end) {
		why = string(r[:audit.MaxReasonLen-len(end)])
	}

	return why + end
}

// lastApproval returns the changes that name the newest verdict of the current phase
// of j: its gate, its subject and its time. The entry of the verdict itself has the same
// subject. It returns nil when the phase has no verdict, for example after a new plan.
//
// Defense in depth: the approval checks its subject too. A subject that an audit entry
// refuses is left out here, so that a damaged row never stops the record of a
// dispatch or of its refusal.
func lastApproval(j *Job) []audit.Change {
	if j.Current < 0 || j.Current >= len(j.Phases) || len(j.Phases[j.Current].Approvals) == 0 {
		return nil
	}

	approvals := j.Phases[j.Current].Approvals
	a := &approvals[len(approvals)-1]
	added := func(key, value string) audit.Change {
		return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
	}

	changes := []audit.Change{added("approvedAt", a.At.UTC().Format(time.RFC3339Nano))}
	if gate := string(typeOf(a.Gate)); audit.ValidateReason(gate) == nil {
		changes = append(changes, added("gate", gate))
	}

	if a.Subject != "" && audit.ValidateReason(a.Subject) == nil {
		changes = append(changes, added("approvedBy", a.Subject))
	}

	return changes
}

// dispatchNow dispatches the job id when ev, the event of a stored verdict, opened
// its last gate. The approval is stored already, so an error goes to the log and
// not to the caller: the next run of the reconcile tries again.
//
// The dispatch acts as the principal of the reconcile, so its function takes no
// context. The address, the access cache and the other values of the request of the
// approver must not decide what that principal may do, and the end of the request must
// not stop it.
func (s *service) dispatchNow(ctx context.Context, ev Event, id ID) {
	if ev != EventApproved || s.dispatchQueued == nil {
		return
	}

	if err := s.dispatchQueued(id); err != nil {
		s.log.WarnContext(ctx, "the job did not dispatch at its approval; the next reconcile tries again",
			slog.String("job", string(id)), slog.String("error", err.Error()))
	}
}
