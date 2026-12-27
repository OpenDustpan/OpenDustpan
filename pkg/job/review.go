package job

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
)

// The reasons of a job that its review request ended.
const (
	ReasonReviewClosed     = "a person closed the review request with no merge"
	ReasonReviewMismatched = "the review request merged into a different branch or without the values of the edits"
)

// errReviewUnread reports that the state of a review request is not known.
var errReviewUnread = errors.New("the server could not read the review request")

// reviewReadTime is the most time that a cancel or an expiry waits for the state
// of a review request.
const reviewReadTime = 10 * time.Second

// mergeClockSkew is the most difference between the clock of the Git host and the
// clock of the server that a merge time can have.
const mergeClockSkew = 5 * time.Minute

// CheckMergeTime returns ErrInvalid when at cannot be the time of a merge of the
// review request of d: it is zero, before the delivery or after now. The time comes
// from the Git host, and it decides which state version closes the job.
func (d *DeliveryResult) CheckMergeTime(at, now time.Time) error {
	if at.IsZero() || at.Before(d.DeliveredAt.Add(-mergeClockSkew)) || at.After(now.Add(mergeClockSkew)) {
		return fmt.Errorf("%w: the time of the merge is not between the delivery and now", ErrInvalid)
	}

	return nil
}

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
// of a review request of j at the time now.
func checkReviewChange(j *Job, c *Change, now time.Time) error {
	// Defense in depth: the reader of the review request and the store check the time
	// too. This check stays so that a wrong time cannot make the store refuse a cancel.
	merged := c.Event == EventMerged && j.Delivery.CheckMergeTime(c.MergedAt, now) == nil
	rejected := c.Event == EventRejected && c.MergedAt.IsZero() &&
		(c.Reason == ReasonReviewClosed || c.Reason == ReasonReviewMismatched)

	if c.Job != j.ID || c.Version != j.Version || !merged && !rejected {
		return fmt.Errorf("%w: the review request of a job cannot make the change %s", ErrInvalid, c.Event)
	}

	return nil
}

// reviewSeen is what a read of a review request found: the change that it makes, or
// nil for none. err is errReviewUnread when the state is not known.
type reviewSeen struct {
	change *Change
	err    error
}

// reviewFirst reads the review request of j with read before a cancel or an expiry,
// and returns what it found. When the state is not known, the caller goes on, because
// a person can cancel while the Git host is down, and its audit entry says so. The
// cleanup of the job then finds a merge that this read did not see.
func reviewFirst(
	ctx context.Context, read func(context.Context, *Job) (Change, bool, error), log *slog.Logger, j *Job,
	now func() time.Time,
) reviewSeen {
	if read == nil || !j.WaitsForReview() {
		return reviewSeen{change: nil, err: nil}
	}

	ctx, cancel := context.WithTimeout(ctx, reviewReadTime)
	defer cancel()

	c, found, err := read(ctx, j)
	if err == nil && found {
		err = checkReviewChange(j, &c, now())
	}

	if err != nil {
		log.WarnContext(ctx, "the state of the review request is not known", slog.String("job", string(j.ID)),
			slog.String("error_class", durable.ErrorClass(err)),
			slog.Bool("timeout", errors.Is(err, context.DeadlineExceeded)))

		return reviewSeen{change: nil, err: errReviewUnread}
	}

	if !found {
		return reviewSeen{change: nil, err: nil}
	}

	return reviewSeen{change: &c, err: nil}
}

// CatchUpKey returns the durable start key of one more operation of KindReviewWatch for
// the job id, at the time at. Two keys of the same minute are equal, so the servers that
// start together share one read.
func CatchUpKey(id ID, at time.Time) string {
	return FollowUpKey(id, KindReviewWatch) + "/" + strconv.FormatInt(at.Unix()/int64(time.Minute/time.Second), 10)
}

// WatchedJob returns the job of the operation of KindReviewWatch with the start key
// key, and false for a key of another operation. The key is the one of FollowUpKey or of
// CatchUpKey.
func WatchedJob(key string) (ID, bool) {
	id, rest, ok := strings.Cut(key, "/"+string(KindReviewWatch))
	if !ok || id == "" {
		return "", false
	}

	if rest == "" {
		return ID(id), true
	}

	minute, ok := strings.CutPrefix(rest, "/")
	if _, err := strconv.ParseUint(minute, 10, 64); err != nil || !ok {
		return "", false
	}

	return ID(id), true
}
