package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// The reasons of a job that its review request ended.
const (
	ReasonReviewClosed     = "a person closed the review request with no merge"
	ReasonReviewMismatched = "the review request merged into a different branch or without the values of the edits"
)

// reviewReadTime is the most time that a cancel or an expiry waits for the state
// of a review request.
const reviewReadTime = 10 * time.Second

// WaitsForReview reports whether j delivered a review request and waits for its
// merge or its close.
func (j *Job) WaitsForReview() bool {
	return j.State == StateAwaitingState && j.Delivery != nil &&
		j.Delivery.Delivery == DeliveryReviewRequest && j.Delivery.MergedAt.IsZero()
}

// ReviewMerged returns the change of j for the merge of its review request at the
// time at on the clock of the Git host.
func ReviewMerged(j *Job, at time.Time) Change { return reviewChange(j, EventMerged, "", at) }

// ReviewRejected returns the change of j for a review request that ended without
// the change of the job. reason is ReasonReviewClosed or ReasonReviewMismatched.
func ReviewRejected(j *Job, reason string) Change {
	return reviewChange(j, EventRejected, reason, time.Time{})
}

func reviewChange(j *Job, ev Event, reason string, at time.Time) Change {
	return Change{
		Job: j.ID, Version: j.Version, Event: ev, Wait: WaitNone, Reason: reason, Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: at, Approval: nil, End: nil,
	}
}

// checkReviewChange returns ErrInvalid for a change that is not one of the changes
// of a review request of j.
func checkReviewChange(j *Job, c *Change) error {
	merged := c.Event == EventMerged && !c.MergedAt.IsZero()
	rejected := c.Event == EventRejected && c.MergedAt.IsZero() &&
		(c.Reason == ReasonReviewClosed || c.Reason == ReasonReviewMismatched)

	if c.Job != j.ID || c.Version != j.Version || !merged && !rejected {
		return fmt.Errorf("%w: the review request of a job cannot make the change %s", ErrInvalid, c.Event)
	}

	return nil
}

// reviewFirst reads the review request of j with read before a cancel or an expiry,
// and returns the change that it makes. It returns false when there is none, and
// when the state is not known: a person can cancel while the Git host is down. The
// cleanup of the job then finds a merge that this read did not see.
func reviewFirst(
	ctx context.Context, read func(context.Context, *Job) (Change, bool, error), log *slog.Logger, j *Job,
) (Change, bool) {
	var none Change

	if read == nil || !j.WaitsForReview() {
		return none, false
	}

	ctx, cancel := context.WithTimeout(ctx, reviewReadTime)
	defer cancel()

	c, found, err := read(ctx, j)
	if err == nil && found {
		err = checkReviewChange(j, &c)
	}

	if err != nil {
		log.WarnContext(ctx, "the state of the review request is not known", slog.String("job", string(j.ID)),
			slog.Bool("timeout", errors.Is(err, context.DeadlineExceeded)))

		return none, false
	}

	return c, found
}

// WatchedJob returns the job of the operation of KindReviewWatch with the start key
// key, and false for a key of another operation.
func WatchedJob(key string) (ID, bool) {
	id, ok := strings.CutSuffix(key, "/"+string(KindReviewWatch))

	return ID(id), ok && id != ""
}
