package writebacksvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"time"

	"opendustpan.org/opendustpan/internal/githostevent"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// catchUpPage is the number of jobs that one query of a list reads.
const catchUpPage = 100

// ReviewEnded acts on the end of the review request that end names. It reads the review
// request of each job of the namespace that waits for one with this number. The event
// gives only the reason to read: Watch asks the Git host.
//
// The number is the last part of the address that the job keeps. It decides, and not
// the repository, because a person can rename a repository while a job waits. A job of a
// different repository with the same number costs one read more and changes nothing.
func (s *Reviews) ReviewEnded(ctx context.Context, end githostevent.ReviewEnd) error {
	var errs []error

	err := s.eachWaiting(ctx, end.Namespace, func(j *job.Job) error {
		if path.Base(j.Delivery.ReviewRequest) == end.ReviewID {
			// One job that cannot be read does not stop the others.
			errs = append(errs, s.Watch(ctx, j.ID))
		}

		return nil
	})

	return errors.Join(append(errs, err)...)
}

// OperationStarter starts durable operations.
type OperationStarter interface {
	Start(ctx context.Context, req durable.StartRequest) (op durable.Operation, created bool, err error)
}

// CatchUp starts one read for each job that waits for its review request, for the
// events that did not arrive. The server calls it one time when it starts. The servers
// that start in the same minute share the reads.
func (s *Reviews) CatchUp(ctx context.Context, start OperationStarter) error {
	if err := s.cfg.Ready(ctx); err != nil {
		return fmt.Errorf("ask for the state of the installation: %w", err)
	}

	at := s.cfg.Now()

	return s.eachWaiting(ctx, "", func(j *job.Job) error {
		_, _, err := start.Start(ctx, durable.StartRequest{
			Key: job.CatchUpKey(j.ID, at), Kind: job.KindReviewWatch, Version: WatchVersion, Input: nil,
		})
		if err != nil {
			return fmt.Errorf("start the read of a review request: %w", err)
		}

		return nil
	})
}

// eachWaiting calls fn for each job of the namespace ns that waits for its review
// request. An empty ns selects each namespace.
func (s *Reviews) eachWaiting(ctx context.Context, ns namespace.Name, fn func(j *job.Job) error) error {
	f := job.Filter{
		Namespace: ns, UnitID: "", States: []job.State{job.StateAwaitingState}, Limit: catchUpPage, After: "",
		StateChangedBefore: time.Time{}, StateChangedAfter: time.Time{},
	}

	for {
		page, err := s.cfg.Jobs.List(ctx, f)
		if err != nil {
			return fmt.Errorf("list the jobs that wait for a review request: %w", err)
		}

		if len(page.Damaged) > 0 {
			s.cfg.Logger.WarnContext(ctx, "the server does not read the review requests of damaged jobs",
				slog.Int("jobs", len(page.Damaged)))
		}

		if err := eachOf(page.Jobs, fn); err != nil {
			return err
		}

		if page.After == "" {
			return nil
		}

		f.After = page.After
	}
}

// eachOf calls fn for each of jobs that waits for its review request.
func eachOf(jobs []job.Job, fn func(j *job.Job) error) error {
	for i := range jobs {
		if !jobs[i].WaitsForReview() {
			continue
		}

		if err := fn(&jobs[i]); err != nil {
			return err
		}
	}

	return nil
}
