package job

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// minUnreadWait is the first wait of a job whose gates cannot be read.
	minUnreadWait = time.Second
	// maxUnreadWait is its longest wait. It is short, because the cause can be the
	// store itself, and then each job of the server waits.
	maxUnreadWait = time.Minute
	// unreadGrowth is the factor between two waits.
	unreadGrowth = 2
)

// unreadGates is what the claimer read of a job before it could not read the
// enforced gates of its unit.
type unreadGates struct {
	op    *durable.Operation
	job   Job
	fence namespace.Fence
}

// holdUnread holds the claim of op, whose job j meets gates that cannot be read.
func holdUnread(op *durable.Operation, j *Job, fence namespace.Fence, cause error) error {
	return &heldError{
		claim: op.Claim, job: j.ID, code: GiveBackGatesUnread, cause: cause,
		unread: &unreadGates{op: op, job: *j, fence: fence},
	}
}

// unreadWait returns the time before the next claim of j reads the gates again.
// It is twice the time since the last hold, in the limits above.
func unreadWait(j *Job, now time.Time) time.Duration {
	if j.Wait != WaitGatesUnread {
		return minUnreadWait
	}

	return min(max(unreadGrowth*now.Sub(j.UpdatedAt), minUnreadWait), maxUnreadWait)
}

// waitUnread gives back the claim of h with a wait and shows the reason on the
// job. The first hold also writes an audit entry in the namespace. It reports
// false when the job does not take the wait: the caller then gives the claim back
// with no wait. A job that ran before its holder was lost takes none: its steps can
// have changed resources, so it does not go back to dispatched.
func (c *DurableClaimer) waitUnread(ctx context.Context, h *heldError) bool {
	if h.unread == nil || h.unread.job.State != StateDispatched {
		return false
	}

	j := &h.unread.job
	wait := unreadWait(j, c.now())

	var entries []audit.Entry
	if j.Wait != WaitGatesUnread {
		entries = []audit.Entry{c.claimEntry(h.unread.op, j, audit.OutcomeDenied, reasonGatesUnread)}
	}

	_, err := c.jobs.Apply(ctx, Change{
		Job:           j.ID,
		Version:       j.Version,
		Event:         EventHeld,
		Wait:          WaitGatesUnread,
		Reason:        "",
		Dispatch:      nil,
		PlanNotBefore: time.Time{},
		Executor:      "",
		Claim:         nil,
		Delivery:      nil,
		MergedAt:      time.Time{},
		Approval:      nil,
		End: &OperationEnd{
			Claim:         h.claim,
			Kind:          EndRelease,
			Refusal:       "",
			Avoid:         nil,
			Delay:         wait,
			Failure:       noFailure(),
			Reported:      false,
			LeaseLost:     false,
			UnstoredState: nil,
			NoPush:        "",
		},
	}, h.unread.fence, entries)
	if err != nil {
		c.log.WarnContext(ctx, "the claim could not store the wait of a job", slog.String("job", logText(string(j.ID))),
			slog.String("error", logText(err.Error())))

		return false
	}

	c.log.WarnContext(ctx, "a job waits: the server cannot read the gates of its unit",
		slog.String("job", logText(string(j.ID))), slog.Duration("wait", wait))

	return true
}

// ValidateEnd returns ErrInvalid for an end that the event of c cannot carry, or that is
// not valid itself. EventHeld needs a release with a wait and the reason of the wait: a
// different end would leave a dispatched job with no operation to claim.
func (c *Change) ValidateEnd() error {
	if c.Event == EventHeld &&
		(c.End == nil || c.End.Kind != EndRelease || c.End.Delay <= 0 || c.Wait != WaitGatesUnread) {
		return fmt.Errorf("%w: the event %s needs a release with a wait for the gates", ErrInvalid, c.Event)
	}

	if c.End == nil {
		return nil
	}

	if !AllowsEnd(c.Event) {
		return fmt.Errorf("%w: event %s cannot end an operation", ErrInvalid, c.Event)
	}

	return c.End.Validate()
}
