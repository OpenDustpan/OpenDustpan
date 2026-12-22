package writebacksvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/configedit"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/runner"
)

// errCanceled means that a cancel arrived and the run made no commit that must
// stay.
var errCanceled = errors.New("a person canceled the job")

// errNoCommit means that a try made no commit, so a next try is safe.
var errNoCommit = errors.New("the Git host made no commit")

// failure is a reason to fail the job with no retry. Its text goes into the
// job.
type failure struct{ reason string }

func (f failure) Error() string { return f.reason }

// run is one claim of one deliver phase.
type run struct {
	s      *Service
	job    *job.Job
	claim  job.PhaseClaim
	host   Host
	change *change
	// begun is true after the run recorded that it starts the commit. From here
	// on a cancel does not stop the run before it knows whether a commit exists.
	begun bool
	// canceled is true after a cancel of the job.
	canceled bool
}

// deliver makes the delivery and records it.
func (r *run) deliver(ctx context.Context) error {
	if err := r.prepare(ctx); err != nil {
		return err
	}

	review, found, err := r.earlierReview(ctx)
	if err != nil {
		return err
	}

	// A person merged or closed the review request before this claim, and its
	// branch can be gone. When it holds the commit of the job, the delivery is
	// done, whoever opened it.
	if found && review.State != forge.ReviewOpen {
		c, findErr := r.reviewCommit(ctx, review.ID)
		if !errors.Is(findErr, forge.ErrNotFound) {
			return r.recordFound(ctx, c, review.URL, findErr)
		}

		found = false
	}

	commit, err := r.commit(ctx)
	if err != nil {
		return err
	}

	if r.job.Spec.Delivery == job.DeliveryDirectPush {
		return r.record(ctx, commit, "")
	}

	if !found {
		review, err = r.openReview(ctx)
		if err != nil {
			return err
		}
	}

	return r.record(ctx, commit, review.URL)
}

// recordFound records a commit that an earlier claim delivered, unless the
// search for it gave err.
func (r *run) recordFound(ctx context.Context, c forge.Commit, review string, err error) error {
	if err != nil {
		return err
	}

	return r.record(ctx, c, review)
}

// prepare opens the connection and computes the commit from the base commit.
func (r *run) prepare(ctx context.Context) error {
	spec := &r.job.Spec
	ns := spec.Unit.Namespace()

	err := r.retry(ctx, func(ctx context.Context) error {
		host, openErr := r.s.cfg.OpenHost(ctx, r.s.entry(ns, spec, r.job.ID, ""), ns, spec.Location.Connection)
		r.host = host

		return openErr
	})
	if err != nil {
		return err
	}

	err = checkPush(r.host, spec.Delivery)
	if err != nil {
		return err
	}

	starter, err := r.s.cfg.People.Starter(ctx, r.job.StartedByID)
	if err != nil {
		return fmt.Errorf("read the person who started the job: %w", err)
	}

	return r.retry(ctx, func(ctx context.Context) error {
		c, changeErr := newChange(ctx, r.host, r.job, starter)
		r.change = c

		return changeErr
	})
}

func (r *run) phase() *job.Phase { return &r.job.Phases[r.claim.Phase] }

// earlierReview returns the review request of the branch of the job, in every
// state, and whether there is one that can count as the delivery.
func (r *run) earlierReview(ctx context.Context) (forge.Review, bool, error) {
	var (
		review forge.Review
		found  bool
	)

	if r.job.Spec.Delivery != job.DeliveryReviewRequest || !job.NeedsCommitLookup(r.phase()) {
		return review, false, nil
	}

	branch, target := r.change.request.Branch, r.change.edits.ref

	err := r.retry(ctx, func(ctx context.Context) error {
		got, own, findErr := r.host.FindReview(ctx, r.change.edits.repo, branch, target)
		if errors.Is(findErr, forge.ErrNotFound) {
			return nil
		}

		if findErr != nil {
			return findErr
		}

		// Defense in depth: the port returns only a review request of this
		// branch in this repository. This check stays so that an adapter with a
		// wrong filter cannot give the review request of a different change.
		if got.Branch != branch || got.FromFork() {
			return forge.Unavailable(0, "the Git host gave a different review request")
		}

		// An open one that a different account opened into another branch is not
		// the delivery. One of the server whose target a person changed is.
		review = got
		found = got.State != forge.ReviewOpen || own || got.Target == target

		return nil
	})

	return review, found, err
}

// reviewCommit returns the commit of the job in the review request id, or
// forge.ErrNotFound.
func (r *run) reviewCommit(ctx context.Context, id string) (forge.Commit, error) {
	var found forge.Commit

	err := r.retry(ctx, func(ctx context.Context) error {
		var findErr error

		found, findErr = r.host.FindReviewCommit(ctx, r.change.edits.repo, id, r.change.delivery(), r.change.since)

		return findErr
	})

	return found, err
}

// commit returns the commit of the job. It makes the commit only when no
// earlier try made it.
func (r *run) commit(ctx context.Context) (forge.Commit, error) {
	if job.NeedsCommitLookup(r.phase()) {
		c, err := r.find(ctx)
		if !errors.Is(err, forge.ErrNotFound) {
			return c, err
		}

		if r.phase().Claims > maxClaims {
			return c, failure{fmt.Sprintf("the server stopped %d times before it made the commit", maxClaims)}
		}
	}

	if err := r.begin(ctx); err != nil {
		return forge.Commit{}, err
	}

	for attempt := 1; ; attempt++ {
		c, err := r.tryCommit(ctx)
		if !errors.Is(err, errNoCommit) {
			return c, err
		}

		if !errors.Is(err, forge.ErrUnavailable) || attempt == maxAttempts {
			return forge.Commit{}, err
		}

		if waitErr := r.pause(ctx, attempt, err); waitErr != nil {
			return forge.Commit{}, waitErr
		}
	}
}

// tryCommit asks the Git host one time for the commit. When the call fails and
// no commit exists, the error wraps errNoCommit and the error of the call.
func (r *run) tryCommit(ctx context.Context) (forge.Commit, error) {
	var made forge.Commit

	err := r.call(ctx, func(ctx context.Context) error {
		var commitErr error

		made, commitErr = r.host.Commit(ctx, r.change.edits.repo, r.change.request)

		return commitErr
	})
	if err == nil {
		return made, r.endStep(ctx, job.WriteBackStepCommit)
	}

	if lost(err) || ctx.Err() != nil {
		return forge.Commit{}, err
	}

	// The Git host can have made the commit and lost the answer.
	found, findErr := r.find(ctx)
	if !errors.Is(findErr, forge.ErrNotFound) {
		return found, findErr
	}

	if r.canceled {
		return forge.Commit{}, errCanceled
	}

	return forge.Commit{}, fmt.Errorf("%w: %w", errNoCommit, err)
}

// begin makes the last checks before the commit and records its start.
func (r *run) begin(ctx context.Context) error {
	var head forge.Commit

	err := r.retry(ctx, func(ctx context.Context) error {
		var headErr error

		head, headErr = r.host.Head(ctx, r.change.edits.repo, r.change.edits.ref)

		return headErr
	})
	if err != nil {
		return err
	}

	// Defense in depth: the Git host adapter refuses a commit when one of its
	// files changed on the branch. This check stays, because a review request
	// commits to a new branch, where the adapter compares nothing.
	err = r.retry(ctx, func(ctx context.Context) error { return r.change.edits.checkStale(ctx, r.host, head.ID) })
	if err != nil {
		return err
	}

	// Defense in depth: the start of the job checked the pool. A person can
	// delete the last pool after it, so this check stays. It does not rely on
	// the start.
	err = r.s.cfg.Pools.RequireJobPool(ctx, r.job.Spec.Unit.Namespace())
	if err != nil {
		return fmt.Errorf("before the commit: %w", err)
	}

	// The intent comes before the commit, so a cleanup never guesses a branch.
	err = r.s.cfg.Recorder.BeginCommit(ctx, r.claim, job.DeliveryIntent{
		Branch: r.change.request.Branch, Changes: r.change.delivery().Changes,
	})
	if errors.Is(err, job.ErrCanceled) {
		return errCanceled
	}

	if err != nil {
		return fmt.Errorf("record the start of the commit: %w", err)
	}

	r.begun = true

	return nil
}

// find returns the commit that an earlier try of the job made, or
// forge.ErrNotFound.
func (r *run) find(ctx context.Context) (forge.Commit, error) {
	var found forge.Commit

	err := r.retry(ctx, func(ctx context.Context) error {
		var findErr error

		found, findErr = r.host.FindCommit(ctx, r.change.edits.repo, r.change.request.Branch, r.change.delivery(),
			r.change.since)

		return findErr
	})

	return found, err
}

func (r *run) openReview(ctx context.Context) (forge.Review, error) {
	// The cleanup of the canceled job deletes the branch.
	if r.canceled {
		return forge.Review{}, errCanceled
	}

	err := r.s.cfg.Recorder.BeginStep(ctx, r.claim, job.WriteBackStepReview)
	if errors.Is(err, job.ErrCanceled) {
		return forge.Review{}, errCanceled
	}

	if err != nil {
		return forge.Review{}, fmt.Errorf("record the start of the review request: %w", err)
	}

	var opened forge.Review

	err = r.retry(ctx, func(ctx context.Context) error {
		var openErr error

		opened, openErr = r.host.OpenReview(ctx, r.change.edits.repo, r.change.review(r.job))

		return openErr
	})
	if err != nil {
		return forge.Review{}, err
	}

	return opened, r.endStep(ctx, job.WriteBackStepReview)
}

func (r *run) endStep(ctx context.Context, name string) error {
	err := r.s.cfg.Recorder.EndStep(ctx, r.claim, job.StepRecord{
		Name: name, Token: r.claim.Claim.Token, ExitCode: 0, StartedAt: time.Time{}, FinishedAt: time.Time{}, Log: nil,
		Earlier: nil, CleanupMode: "", RunAs: nil,
	})
	if err != nil {
		return fmt.Errorf("record the end of the step %s: %w", name, err)
	}

	return nil
}

func (r *run) record(ctx context.Context, c forge.Commit, review string) error {
	err := r.s.cfg.Recorder.Delivered(ctx, r.claim, job.DeliveryResult{
		Delivery: r.job.Spec.Delivery, Commit: c.ID, Branch: r.change.request.Branch, ReviewRequest: review,
		MergedAt: time.Time{}, DeliveredAt: c.Time,
	})
	if err != nil {
		return fmt.Errorf("record the delivery: %w", err)
	}

	return nil
}

// retry calls fn until it gives an answer, at most maxAttempts times.
func (r *run) retry(ctx context.Context, fn func(ctx context.Context) error) error {
	for attempt := 1; ; attempt++ {
		err := r.call(ctx, fn)
		if !errors.Is(err, forge.ErrUnavailable) || attempt == maxAttempts || ctx.Err() != nil {
			return err
		}

		if waitErr := r.pause(ctx, attempt, err); waitErr != nil {
			return waitErr
		}
	}
}

// pause waits before the next try: the time that the Git host asks for, or a
// time that doubles, and never more than maxBackoff.
func (r *run) pause(ctx context.Context, attempt int, err error) error {
	d := firstBackoff << (attempt - 1)
	if after, ok := forge.RetryAfter(err); ok {
		d = after
	}

	return r.s.cfg.Wait(ctx, min(d, maxBackoff))
}

// call renews the claim and then calls fn with a time limit.
func (r *run) call(ctx context.Context, fn func(ctx context.Context) error) error {
	c, err := r.s.cfg.Claimer.Renew(ctx, r.claim, lease)

	switch {
	case err == nil:
		r.claim = c
	case !errors.Is(err, job.ErrCanceled):
		return fmt.Errorf("renew the claim: %w", err)
	case !r.begun:
		return errCanceled
	default:
		// The claim stays live until its expiry. The run must learn whether the
		// commit exists, and a push cannot be undone.
		r.canceled = true
	}

	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	err = fn(callCtx)
	if err != nil && callCtx.Err() != nil && ctx.Err() == nil {
		return forge.Unavailable(0, "the Git host did not answer in time")
	}

	return err
}

// lost reports whether err means that the run no longer holds the phase.
func lost(err error) bool {
	return errors.Is(err, job.ErrClaimLost) || errors.Is(err, namespace.ErrFenced)
}

// end ends the claim after the run ended with err.
func (r *run) end(ctx context.Context, err error) error {
	switch {
	case err == nil:
		return r.finish(ctx, job.Outcome{Succeeded: true, Message: ""})
	case lost(err):
		// Another holder has the phase, or nobody can write to it.
		return fmt.Errorf("write-back of the job %s: %w", r.job.ID, err)
	case errors.Is(err, errCanceled):
		return r.release(ctx)
	}

	reason, final := reasonOf(err)
	if ctx.Err() != nil || !final {
		// The server stops, or a store did not answer. The next claim goes on.
		return errors.Join(fmt.Errorf("write-back of the job %s: %w", r.job.ID, err), r.release(ctx))
	}

	if auditErr := r.auditFailure(ctx, err); auditErr != nil {
		return errors.Join(auditErr, r.release(ctx))
	}

	r.s.cfg.Logger.InfoContext(ctx, "write-back failed",
		slog.String("job", string(r.job.ID)), slog.String("reason", reason))

	return r.finish(ctx, job.Outcome{Succeeded: false, Message: reason})
}

func (r *run) finish(ctx context.Context, o job.Outcome) error {
	if err := r.s.cfg.Claimer.Finish(ctx, r.claim, o); err != nil {
		return fmt.Errorf("end the write-back of the job %s: %w", r.job.ID, err)
	}

	return nil
}

func (r *run) release(ctx context.Context) error {
	if err := r.s.cfg.Claimer.Release(ctx, r.claim, job.ReleaseGiveBack); err != nil {
		return fmt.Errorf("give back the write-back of the job %s: %w", r.job.ID, err)
	}

	return nil
}

// The reasons of a failed job. They hold no text of the Git host.
const (
	reasonNotOurs = "a commit with the trailer of this job was not made by the Git host connection. " +
		"The job did not record it. Ask an operator to read the audit log."
	reasonIntent = "this version of the server makes a different commit for the edit than the version that started it. " +
		"Send the edit again."
	reasonNoPool = "the namespace has no runner pool for jobs, so the server did not write to the Git host. " +
		"Make a pool, then send the edit again."
)

// maxReasonRunes is the longest reason that the run gives to a job.
const maxReasonRunes = 500

// reasonOf returns the text for the job for an error that a retry cannot pass,
// and false for an error of the server.
func reasonOf(err error) (string, bool) {
	if f, ok := errors.AsType[failure](err); ok {
		return short(f.reason), true
	}

	for _, known := range []struct {
		is     error
		reason string
	}{
		{forge.ErrUntrustedCommit, reasonNotOurs},
		{runner.ErrPoolRequired, reasonNoPool},
		{job.ErrConflict, reasonIntent},
		{errNoChange, "the files have these values already, so there is nothing to commit."},
		{forge.ErrAuth, "the Git host connection is not usable. Check the connection of the namespace."},
		{forge.ErrConnectionNotFound, "the Git host connection of the job does not exist."},
		{forge.ErrRefused, "the Git host refused the write. Check the branch rules and the permissions of the connection."},
		{forge.ErrConflict, "a file of the edit, or the branch of the job, changed on the Git host. Send the edit again."},
		{forge.ErrNotFound, "the Git host does not have the repository, the branch or the base commit."},
		{forge.ErrTooLarge, "a file of the edit is too large."},
		{forge.ErrUnsupported, "the Git host connection cannot do this write."},
		{forge.ErrInvalid, "the Git host adapter refused the request of the job."},
		{forge.ErrUnavailable, fmt.Sprintf("the Git host did not answer after %d tries. Send the edit again.", maxAttempts)},
	} {
		if errors.Is(err, known.is) {
			return known.reason, true
		}
	}

	// These errors name the file and the key, and hold no value.
	for _, is := range []error{
		configedit.ErrInvalid, configedit.ErrFile, configedit.ErrSecret, job.ErrInvalid, job.ErrUnsupported,
	} {
		if errors.Is(err, is) {
			return short(err.Error()), true
		}
	}

	return "", false
}

func short(s string) string {
	if r := []rune(s); len(r) > maxReasonRunes {
		return string(r[:maxReasonRunes]) + "..."
	}

	return s
}
