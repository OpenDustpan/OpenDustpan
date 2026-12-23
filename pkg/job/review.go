package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// ReviewState is what a person did with the review request of a job.
type ReviewState string

// The states of a review request.
const (
	// ReviewOpen: nobody merged or closed it.
	ReviewOpen ReviewState = "open"
	// ReviewMerged: it merged into the branch of the code location, and the files
	// have the values of the edits.
	ReviewMerged ReviewState = "merged"
	// ReviewClosed: a person closed it with no merge.
	ReviewClosed ReviewState = "closed"
	// ReviewMismatched: it merged into a different branch, or the files do not have
	// the values of the edits.
	ReviewMismatched ReviewState = "mismatched"
)

// The reasons of a job that its review request ended.
const (
	ReasonReviewClosed     = "a person closed the review request with no merge"
	ReasonReviewMismatched = "the review request merged into a different branch or without the values of the edits"
)

// reviewReadTime is the most time that a cancel or an expiry waits for the state
// of a review request.
const reviewReadTime = 10 * time.Second

// ReviewResult is the state of a review request. MergedAt is the time of the merge
// on the clock of the Git host, and is set only for ReviewMerged.
type ReviewResult struct {
	State    ReviewState
	MergedAt time.Time
}

// ReviewReader reads the review request of a job from its Git host.
type ReviewReader interface {
	// ReadReview returns the state of the review request of j, for which
	// Job.WaitsForReview is true. Each error means that the state is not known.
	ReadReview(ctx context.Context, j *Job) (ReviewResult, error)
}

// WaitsForReview reports whether j delivered a review request and waits for its
// merge or its close.
func (j *Job) WaitsForReview() bool {
	return j.State == StateAwaitingState && j.Delivery != nil &&
		j.Delivery.Delivery == DeliveryReviewRequest && j.Delivery.MergedAt.IsZero()
}

// ReviewChange returns the change that r makes to j: EventMerged for a merge, and
// EventRejected with its reason for a close and for a merge that is not the one of
// the job. It returns false when the review request is open or j does not wait for
// one, and ErrInvalid for a result that is not valid.
func ReviewChange(j *Job, r ReviewResult) (Change, bool, error) {
	c := Change{
		Job: j.ID, Version: j.Version, Event: EventRejected, Wait: WaitNone, Reason: "", Dispatch: nil,
		PlanNotBefore: time.Time{}, Executor: "", Claim: nil, Delivery: nil, MergedAt: time.Time{}, Approval: nil,
		End: nil,
	}

	if (r.State == ReviewMerged) == r.MergedAt.IsZero() {
		return c, false, fmt.Errorf("%w: a review request has a merge time only when it merged", ErrInvalid)
	}

	switch r.State {
	case ReviewOpen:
		return c, false, nil
	case ReviewMerged:
		c.Event, c.MergedAt = EventMerged, r.MergedAt
	case ReviewClosed:
		c.Reason = ReasonReviewClosed
	case ReviewMismatched:
		c.Reason = ReasonReviewMismatched
	default:
		return c, false, fmt.Errorf("%w: the state %q of a review request is not known", ErrInvalid, string(r.State))
	}

	return c, j.WaitsForReview(), nil
}

// reviewFirst reads the review request of j before a cancel or an expiry, and
// returns the change that it makes. It returns false when there is none, and when
// the state is not known: a person can cancel while the Git host is down. The
// cleanup of the job then finds a merge that this read did not see.
func reviewFirst(ctx context.Context, reader ReviewReader, log *slog.Logger, j *Job) (Change, bool) {
	var none Change

	if reader == nil || !j.WaitsForReview() {
		return none, false
	}

	ctx, cancel := context.WithTimeout(ctx, reviewReadTime)
	defer cancel()

	r, err := reader.ReadReview(ctx, j)
	if err == nil {
		var (
			c     Change
			found bool
		)

		c, found, err = ReviewChange(j, r)
		if err == nil {
			return c, found
		}
	}

	log.WarnContext(ctx, "the state of the review request is not known", slog.String("job", string(j.ID)),
		slog.Bool("timeout", errors.Is(err, context.DeadlineExceeded)))

	return none, false
}

// WatchedJob returns the job of the operation of KindReviewWatch with the start key
// key, and false for a key of another operation.
func WatchedJob(key string) (ID, bool) {
	id, ok := strings.CutSuffix(key, "/"+string(KindReviewWatch))

	return ID(id), ok && id != ""
}
