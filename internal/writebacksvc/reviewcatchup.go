package writebacksvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/githostevent"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/maintenance"
	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// catchUpPage is the number of jobs that one query of a list reads.
	catchUpPage = 100
	// catchUpEvery is the time between two reads that CatchUp starts. A read costs
	// about three calls, and the app has 80 in one minute for all namespaces, so the
	// catch-up takes about 15 of them.
	catchUpEvery = 12 * time.Second
	// keepUpEvery is the time between two looks at the state of the installation, and the
	// wait before a catch-up that failed starts again.
	keepUpEvery = 30 * time.Second
	// renamedPerWindow is the most reads of one namespace in one window for events that
	// name a different repository than the job.
	renamedPerWindow = 5
)

// errEarly reports that an event says that a review request ended, and the Git host says
// that it is open. The Git host can answer from a copy that is behind the event.
var errEarly = errors.New("the Git host says that the review request did not end")

// errTooManyRenamed is the error of the budget of the events of other repositories.
var errTooManyRenamed = errors.New("too many events of repositories with a different name")

// ReviewEnded acts on the end of the review request that end names. It reads the review
// request of each job of the namespace that waits for one with this number. The event
// gives only the reason to read: Watch asks the Git host.
//
// The number is the last part of the address that the job keeps. The name of the
// repository does not decide alone, because a person can rename a repository while a job
// waits. An event with a different name can also come from a different repository of the
// installation, where a person with no rights can close and open a review request again
// and again. So the reads for such events have a budget. An event above it returns an error,
// so that the operation tries it again later and the end of a job is not lost.
//
// When the Git host says that the review request is open, the first run returns an error,
// so that the operation reads one time more.
func (s *Reviews) ReviewEnded(ctx context.Context, end githostevent.ReviewEnd) error {
	var errs []error

	err := s.eachWaiting(ctx, end.Namespace, func(j *job.Job) error {
		if path.Base(j.Delivery.ReviewRequest) != end.ReviewID {
			return nil
		}

		if err := s.mayRead(ctx, j, &end); err != nil {
			errs = append(errs, err)

			return nil
		}

		// One job that cannot be read does not stop the others.
		ended, err := s.readEnd(ctx, j.ID)
		if err == nil && !ended && end.First {
			err = errEarly
		}

		errs = append(errs, err)

		return nil
	})

	return errors.Join(append(errs, err)...)
}

// mayRead returns an error when the event end may not cause a read of the review request
// of j now.
func (s *Reviews) mayRead(ctx context.Context, j *job.Job, end *githostevent.ReviewEnd) error {
	if strings.EqualFold(j.Spec.Location.Repository, end.Repo) {
		return nil
	}

	if err := s.renamed.take(end.Namespace.String(), s.cfg.Now()); err != nil {
		s.cfg.Logger.WarnContext(
			ctx,
			"the server reads a review request later, because its event names a different repository",
			slog.String("job", string(j.ID)),
			slog.String("reason", err.Error()),
		)

		return err
	}

	return nil
}

// OperationStarter starts durable operations.
type OperationStarter interface {
	Start(ctx context.Context, req durable.StartRequest) (op durable.Operation, created bool, err error)
}

// KeepUp calls CatchUp and then looks at the state of the installation until ctx ends.
// After a maintenance, or a time in which the store did not answer, the server lost
// events, so it calls CatchUp again. A maintenance that begins and ends between two looks
// goes unseen.
func (s *Reviews) KeepUp(ctx context.Context, start OperationStarter) {
	missed, logged := true, ""

	for {
		var err error
		if missed {
			err = s.CatchUp(ctx, start)
		} else {
			err = s.ready(ctx)
		}

		if ctx.Err() != nil {
			return
		}

		missed, logged = err != nil, s.logMissed(ctx, err, logged)

		if s.cfg.Sleep(ctx, keepUpEvery) != nil {
			return
		}
	}
}

// logMissed writes one line for each cause that keeps the server from its events or from
// its catch-up, and returns the cause. before is the cause of the last look.
func (s *Reviews) logMissed(ctx context.Context, err error, before string) string {
	if err == nil {
		return ""
	}

	cause := durable.ErrorClass(err)
	if errors.Is(err, maintenance.ErrInMaintenance) {
		cause = "maintenance"
	}

	if cause != before {
		s.cfg.Logger.WarnContext(ctx,
			"events of the Git hosts can get lost now; the server reads the review requests later",
			slog.String("cause", cause))
	}

	return cause
}

// CatchUp starts one read for each job that waits for its review request, for the
// events that did not arrive. The server calls it when it starts, and after a time in
// which it could not record events. The servers that call it in the same minute share
// the reads.
//
// It waits after each read that it starts, so that many waiting jobs do not use up the
// calls that the namespaces share. A maintenance that begins during this time ends the
// catch-up with an error, because a job that already had its read can lose an event.
func (s *Reviews) CatchUp(ctx context.Context, start OperationStarter) error {
	if err := s.ready(ctx); err != nil {
		return err
	}

	at := s.cfg.Now()

	return s.eachWaiting(ctx, "", func(j *job.Job) error {
		if err := s.ready(ctx); err != nil {
			return err
		}

		_, created, err := start.Start(ctx, durable.StartRequest{
			Key: job.CatchUpKey(j.ID, at), Kind: job.KindReviewWatch, Version: WatchVersion, Input: nil,
		})
		if err != nil {
			return fmt.Errorf("start the read of a review request: %w", err)
		}

		if !created {
			return nil
		}

		return s.cfg.Sleep(ctx, catchUpEvery)
	})
}

// sleep waits for d or for the end of ctx.
func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return fmt.Errorf("wait before the next read of a review request: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}

// ready returns an error when the server cannot record an event now: in maintenance, or
// when the store does not answer.
func (s *Reviews) ready(ctx context.Context) error {
	if err := s.cfg.Ready(ctx); err != nil {
		return fmt.Errorf("ask for the state of the installation: %w", err)
	}

	return nil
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
