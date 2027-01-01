package writebacksvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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

// errPanic means that the run panicked. The next claim tries again, and
// maxClaims ends the tries.
var errPanic = errors.New("the write-back panicked")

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
	// unrecorded is true while a commit can exist that the job does not name: from
	// the start of a commit until a search says that there is none.
	unrecorded bool
	// late is true after a commit call with no clear answer, also one that an
	// earlier claim started a short time ago. The Git host can make
	// that commit after the search, so the search does not clear unrecorded.
	late bool
	// reopened is true after the Git host refused the credential and the run opened
	// the connection again. The next refusal is final.
	reopened bool
	// sent is true after this run called the Git host for the commit.
	sent bool
	// unclear is true after such a call whose error is not a clear refusal, and after a search
	// of a branch that the run could not read. The commit can exist then.
	unclear bool
}

// deliver makes the delivery and records it.
func (r *run) deliver(ctx context.Context) error {
	// An earlier claim recorded the delivery and stopped before the end of the
	// phase. No later answer of the Git host changes it.
	if r.job.Delivery != nil {
		return nil
	}

	// This comes before the first call, so a delivery that waits costs nothing.
	key := connectionKey(r.job.Spec.Unit.Namespace(), r.job.Spec.Location.Connection)
	if d := r.s.deliveries.turn(key, r.s.cfg.Now()); d > 0 {
		return waitError{d}
	}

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

	err := r.open(ctx)
	if err != nil {
		return err
	}

	var starter Starter

	err = limited(ctx, func(ctx context.Context) error {
		var readErr error

		starter, readErr = r.s.cfg.People.Starter(ctx, ns, spec.Location.Connection, r.job.StartedByID)

		return readErr
	})
	if err != nil {
		return fmt.Errorf("read the person who started the job: %w", err)
	}

	r.change, err = newChange(ctx, r.read, r.job, starter)

	return err
}

// read is the reader of the run. It tries each file again, so the number of the
// files does not matter.
func (r *run) read(ctx context.Context, repo, commit, file string) ([]byte, error) {
	var got []byte

	err := r.retry(ctx, func(ctx context.Context) error {
		var readErr error

		got, readErr = read(ctx, r.host, repo, commit, file)

		return readErr
	})

	return got, err
}

// needsLookup reports whether an earlier claim can have made the commit.
//
// Defense in depth: the store writes the intent of the job and the begin of the
// commit step in one transaction, and NeedsCommitLookup reads the step. The check
// of the intent stays, so that a claim after a wait searches for the commit also
// when a step record is missing.
//
// The token of the claim counts the claims of the operation. A restore can bring
// back an earlier row of the job and keep the operation, so the row can miss a
// claim that made the commit.
func (r *run) needsLookup() bool {
	return r.job.Intent != nil || job.NeedsCommitLookup(r.phase()) ||
		r.claim.Claim.Token-int64(r.phase().Waits) > 1
}

// missesClaim reports whether the operation of a had a claim that the row of the job
// does not have, for example after a restore. That claim can have made the commit.
// A claim that the server gave back before the job changed counts too. The search
// for the commit then clears the doubt.
func missesClaim(a *job.Assignment) bool {
	return a.Claim.Claim.Token > int64(a.Job.Phases[a.Claim.Phase].Claims)
}

func (r *run) phase() *job.Phase { return &r.job.Phases[r.claim.Phase] }

// earlierReview returns the review request of the branch of the job, in every
// state, and whether there is one that can count as the delivery.
func (r *run) earlierReview(ctx context.Context) (forge.Review, bool, error) {
	var (
		review forge.Review
		found  bool
	)

	if r.job.Spec.Delivery != job.DeliveryReviewRequest || !r.needsLookup() {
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
	if r.needsLookup() {
		c, err := r.find(ctx)
		if !errors.Is(err, forge.ErrNotFound) {
			return c, err
		}

		if r.exhausted(nil) {
			return c, failure{fmt.Sprintf("the server stopped %d times before it made the commit", r.tries()-1)}
		}
	}

	if err := r.begin(ctx); err != nil {
		return r.landed(ctx, err)
	}

	for attempt := 1; ; attempt++ {
		reopened := r.reopened

		c, err := r.tryCommit(ctx)
		if !errors.Is(err, errNoCommit) {
			return c, err
		}

		// The search after the try can have opened the connection again already.
		if !reopened && errors.Is(err, forge.ErrAuth) {
			err = r.reopen(ctx)
		} else {
			err = r.nextTry(ctx, attempt, err)
		}

		if err != nil {
			return forge.Commit{}, err
		}
	}
}

// flightTime is the time after the begin of the commit step in which a commit call
// of that claim can still land. The step has maxAttempts calls with a search and a
// wait after each one, so the last call can start many minutes after the begin.
const flightTime = 30 * time.Minute

// inFlight reports whether a commit call of an earlier claim can still land.
func (r *run) inFlight() bool {
	return slices.ContainsFunc(r.phase().Steps, func(s job.StepRecord) bool {
		return s.Name == job.WriteBackStepCommit && r.s.cfg.Now().Sub(s.StartedAt) < flightTime
	})
}

// landed handles the error err of begin. The commit of an earlier claim can land
// between the search and the checks, and the checks then see it as the change of
// another person. So it searches one more time.
func (r *run) landed(ctx context.Context, err error) (forge.Commit, error) {
	if !r.late || lost(err) || errors.Is(err, errCanceled) {
		return forge.Commit{}, err
	}

	c, findErr := r.find(ctx)
	if errors.Is(findErr, forge.ErrNotFound) {
		return forge.Commit{}, err
	}

	// An error that ends the job keeps err too: err can be a refusal, and the audit
	// log needs it. After a different error the next claim makes the checks again.
	if _, final := reasonOf(findErr); findErr != nil && final {
		return c, errors.Join(findErr, err)
	}

	return c, findErr
}

// tryCommit asks the Git host one time for the commit. When the call fails and
// no commit exists, the error wraps errNoCommit and the error of the call.
func (r *run) tryCommit(ctx context.Context) (forge.Commit, error) {
	var made forge.Commit

	// Each earlier try made no commit. So after a cancel, the run stops here and
	// does not write.
	err := r.renew(ctx)
	if err != nil {
		return made, err
	}

	if r.canceled {
		return made, errCanceled
	}

	r.unrecorded, r.sent = true, true

	err = r.bounded(ctx, func(ctx context.Context) error {
		var commitErr error

		made, commitErr = r.host.Commit(ctx, r.change.edits.repo, r.change.request)

		return commitErr
	})
	if err == nil {
		return made, r.endStep(ctx, job.WriteBackStepCommit)
	}

	r.late = r.late || errors.Is(err, forge.ErrUnavailable)
	r.unclear = r.unclear || !refusedCommit(err)

	// The Git host can have made the commit and lost the answer.
	found, findErr := r.find(ctx)
	if !errors.Is(findErr, forge.ErrNotFound) {
		return found, findErr
	}

	if confirmErr := r.confirmNoPush(ctx); lost(confirmErr) {
		return forge.Commit{}, confirmErr
	}

	if r.canceled {
		return forge.Commit{}, errCanceled
	}

	return forge.Commit{}, fmt.Errorf("%w: %w", errNoCommit, err)
}

// confirmNoPush reads the branch of a direct push after a search that found no commit. A Git host
// gives the answer "not found" also for a branch that the connection can no longer see. So only a
// branch that the run can still read makes the empty search count.
func (r *run) confirmNoPush(ctx context.Context) error {
	if r.unclear || r.job.Spec.Delivery != job.DeliveryDirectPush {
		return nil
	}

	// A panic in the read leaves the result not known.
	r.unclear = true

	err := r.retry(ctx, func(ctx context.Context) error {
		_, headErr := r.host.Head(ctx, r.change.edits.repo, r.change.request.Branch)

		return headErr
	})
	r.unclear = err != nil

	return err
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
	err = r.change.edits.checkStale(ctx, r.read, head.ID, r.job.Spec.Delivery)
	if err != nil {
		return err
	}

	// Defense in depth: the start of the job checked the pool. A person can
	// delete the last pool after it, so this check stays. It does not rely on
	// the start.
	err = limited(ctx, func(ctx context.Context) error {
		return r.s.cfg.Pools.RequireJobPool(ctx, r.job.Spec.Unit.Namespace())
	})
	if err != nil {
		return fmt.Errorf("before the commit: %w", err)
	}

	// The intent comes before the commit, so a cleanup never guesses a branch.
	err = limited(ctx, func(ctx context.Context) error {
		return r.s.cfg.Recorder.BeginCommit(ctx, r.claim, job.DeliveryIntent{
			Branch: r.change.request.Branch, Changes: r.change.delivery().Changes,
		})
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

	switch {
	case err == nil:
		r.unrecorded = true
	case errors.Is(err, forge.ErrNotFound) && !r.late:
		r.unrecorded = false
	default:
		// The search does not tell the result.
	}

	return found, err
}

func (r *run) openReview(ctx context.Context) (forge.Review, error) {
	// After a cancel, the cleanup deletes the branch.
	err := limited(ctx, func(ctx context.Context) error {
		return r.s.cfg.Recorder.BeginStep(ctx, r.claim, job.WriteBackStepReview)
	})
	if errors.Is(err, job.ErrCanceled) {
		return forge.Review{}, errCanceled
	}

	if err != nil {
		return forge.Review{}, fmt.Errorf("record the start of the review request: %w", err)
	}

	// The run knows the commit now, so a cancel stops the next call.
	r.begun = false

	var opened forge.Review

	err = r.retry(ctx, func(ctx context.Context) error {
		var openErr error

		opened, openErr = r.host.OpenReview(ctx, r.change.edits.repo, r.change.review(r.job))

		return openErr
	})
	if err != nil {
		return forge.Review{}, err
	}

	// Defense in depth: the adapter compares its answer with the request too.
	// This check stays so that a different adapter cannot make the job record the
	// review request of a different change.
	if opened.Branch != r.change.request.Branch || opened.Target != r.change.edits.ref || opened.FromFork() {
		return forge.Review{}, failure{"the Git host opened a different review request than the job asked for."}
	}

	return opened, r.endStep(ctx, job.WriteBackStepReview)
}

func (r *run) endStep(ctx context.Context, name string) error {
	err := limited(ctx, func(ctx context.Context) error {
		return r.s.cfg.Recorder.EndStep(ctx, r.claim, job.StepRecord{
			Name:        name,
			Token:       r.claim.Claim.Token,
			ExitCode:    0,
			StartedAt:   time.Time{},
			FinishedAt:  time.Time{},
			Log:         nil,
			Earlier:     nil,
			CleanupMode: "",
			RunAs:       nil,
		})
	})
	if err != nil {
		return fmt.Errorf("record the end of the step %s: %w", name, err)
	}

	return nil
}

func (r *run) record(ctx context.Context, c forge.Commit, review string) error {
	err := limited(ctx, func(ctx context.Context) error {
		return r.s.cfg.Recorder.Delivered(ctx, r.claim, job.DeliveryResult{
			Delivery: r.job.Spec.Delivery, Commit: c.ID, Branch: r.change.request.Branch, ReviewRequest: review,
			MergedAt: time.Time{}, DeliveredAt: c.Time,
		})
	})
	if err != nil {
		return fmt.Errorf("record the delivery: %w", err)
	}

	return nil
}

// tryAgain reports whether the run waits and calls the Git host again after err.
// The budget of the app is empty for all calls, so the run gives the phase back
// and keeps its tries.
func tryAgain(err error, attempt int) bool {
	return errors.Is(err, forge.ErrUnavailable) && !errors.Is(err, forge.ErrAppBudget) && attempt < maxAttempts
}

// open opens the connection of the job and checks that it can make the delivery.
func (r *run) open(ctx context.Context) error {
	spec := &r.job.Spec
	ns := spec.Unit.Namespace()

	err := r.retry(ctx, func(ctx context.Context) error {
		host, openErr := r.s.cfg.OpenHost(ctx, r.s.entry(ns, spec, r.job.ID, ""), ns, spec.Location.Connection)
		if openErr == nil {
			r.host = host
		}

		return openErr
	})
	if err != nil {
		return err
	}

	return checkPush(r.host, spec.Delivery)
}

// reopen opens the connection again, one time for each run. The server keeps an
// open connection and its tokens for some time, and the Git host can end a token
// earlier. The connection itself can still be good then.
func (r *run) reopen(ctx context.Context) error {
	if r.reopened {
		return nil
	}

	r.reopened = true

	return r.open(ctx)
}

// retry calls fn until it gives an answer, at most maxAttempts times, and one more
// time with a new connection when the Git host refuses the credential.
func (r *run) retry(ctx context.Context, fn func(ctx context.Context) error) error {
	for attempt := 1; ; attempt++ {
		err := r.call(ctx, fn)
		if errors.Is(err, forge.ErrAuth) && r.host != nil && !r.reopened {
			if openErr := r.reopen(ctx); openErr != nil {
				return openErr
			}

			err = r.call(ctx, fn)
		}

		if err == nil || ctx.Err() != nil {
			return err
		}

		if endErr := r.nextTry(ctx, attempt, err); endErr != nil {
			return endErr
		}
	}
}

// nextTry waits before the try after attempt, which gave err. It returns err when
// another try cannot help.
func (r *run) nextTry(ctx context.Context, attempt int, err error) error {
	if !tryAgain(err, attempt) {
		return err
	}

	return r.pause(ctx, attempt, err)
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
	if err := r.renew(ctx); err != nil {
		return err
	}

	return r.bounded(ctx, fn)
}

// renew renews the claim. After a cancel it returns errCanceled, or sets
// r.canceled when the run must first learn whether the commit exists.
func (r *run) renew(ctx context.Context) error {
	var c job.PhaseClaim

	err := limited(ctx, func(ctx context.Context) error {
		var renewErr error

		c, renewErr = r.s.cfg.Claimer.Renew(ctx, r.claim, lease)

		return renewErr
	})

	switch {
	case err == nil:
		r.claim = c
	case !errors.Is(err, job.ErrCanceled):
		return fmt.Errorf("renew the claim: %w", err)
	case !r.begun:
		return errCanceled
	default:
		// The claim stays live until its expiry, and a push cannot be undone.
		r.canceled = true
	}

	return nil
}

// bounded calls the Git host with a time limit.
func (r *run) bounded(ctx context.Context, fn func(ctx context.Context) error) error {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	err := fn(callCtx)
	if err != nil && callCtx.Err() != nil && ctx.Err() == nil {
		return forge.Unavailable(0, "the Git host did not answer in time")
	}

	return err
}

// limited calls a dependency of the server with a time limit, so that a store
// that does not answer cannot hold the only loop.
func limited(ctx context.Context, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	return fn(ctx)
}

// lost reports whether err means that the run no longer holds the phase.
func lost(err error) bool {
	return errors.Is(err, job.ErrClaimLost) || errors.Is(err, namespace.ErrFenced)
}

// end ends the claim after the run ended with err.
func (r *run) end(ctx context.Context, err error) error {
	untrusted := errors.Is(err, forge.ErrUntrustedCommit)

	if d, ok := r.waits(err); ok {
		return r.postpone(ctx, d)
	}

	if err != nil && !errors.Is(err, errCanceled) {
		// The reason of the job has a fixed text. The class of the error helps the
		// operator, and has no text of the Git host.
		r.s.cfg.Logger.WarnContext(ctx, "write-back did not end well", slog.String("job", string(r.job.ID)),
			slog.String("error", errorClass(err)))
	}

	switch {
	case err == nil:
		return r.finish(
			ctx,
			job.Outcome{LeaseLost: false, Succeeded: true, Message: "", ResourcesLeft: nil, UnstoredState: nil},
		)
	case lost(err):
		// Another holder has the phase, or nobody can write to it.
		return fmt.Errorf("write-back of the job %s: %w", r.job.ID, err)
	case errors.Is(err, errCanceled), r.canceled && !untrusted:
		// The job ends canceled, or failed when a push can exist.
		return r.stop(ctx)
	}

	reason, final := r.reason(err)
	if ctx.Err() != nil || !final {
		// The server stops, or a store did not answer. The next claim goes on.
		return errors.Join(fmt.Errorf("write-back of the job %s: %w", r.job.ID, err), r.release(ctx))
	}

	if auditErr := r.auditFailure(ctx, err); auditErr != nil {
		return errors.Join(auditErr, r.release(ctx))
	}

	r.s.cfg.Logger.InfoContext(ctx, "write-back failed",
		slog.String("job", string(r.job.ID)), slog.String("reason", reason))

	if cause, ok := r.noPush(); ok {
		return r.endWithoutPush(ctx, cause, reason)
	}

	return r.finish(
		ctx,
		job.Outcome{LeaseLost: false, Succeeded: false, Message: reason, ResourcesLeft: nil, UnstoredState: nil},
	)
}

// stop ends the claim after a cancel.
func (r *run) stop(ctx context.Context) error {
	if cause, ok := r.noPush(); ok {
		return r.endWithoutPush(ctx, cause, errCanceled.Error())
	}

	return r.release(ctx)
}

// refusedCommit reports whether err is a clear refusal of a commit call: the Git host answered,
// and it made no commit. It is an allowlist, so an error that is not known is not a refusal.
func refusedCommit(err error) bool {
	return !errors.Is(err, forge.ErrUnavailable) &&
		slices.ContainsFunc([]error{
			forge.ErrRefused, forge.ErrConflict, forge.ErrNotFound, forge.ErrInvalid, forge.ErrAuth,
		}, func(known error) bool { return errors.Is(err, known) })
}

// noPush reports whether this run knows that its direct push made no commit, and why. It must
// know the answer of each call for the commit. So an earlier claim that began the push, a call
// with no clear answer, a search that did not end, and a branch that the run cannot read leave the
// result not known.
func (r *run) noPush() (job.NoPushCause, bool) {
	switch {
	case r.job.Spec.Delivery != job.DeliveryDirectPush, r.job.Intent != nil, !r.begun, r.unclear, r.unrecorded:
		return "", false
	case r.sent:
		return job.NoPushRefused, true
	default:
		return job.NoPushNotSent, true
	}
}

func (r *run) endWithoutPush(ctx context.Context, cause job.NoPushCause, message string) error {
	if err := r.s.cfg.Claimer.EndWithoutPush(ctx, r.claim, cause, message); err != nil {
		return fmt.Errorf("end the write-back of the job %s that made no commit: %w", r.job.ID, err)
	}

	return nil
}

// exhausted reports whether the phase had too many claims to try again after
// err. A short failure of a store uses many claims, so the time since the first
// claim counts too. A panic comes from the job itself in most cases, so the time
// does not help it.
func (r *run) exhausted(err error) bool {
	return r.tries() > maxClaims &&
		(errors.Is(err, errPanic) || r.s.cfg.Now().Sub(r.phase().StartedAt) > giveUpAfter)
}

// tries is the number of the claims that did not only wait.
func (r *run) tries() int { return r.phase().Claims - r.phase().Waits }

// reason returns the text for the job, and false when a next claim can help.
func (r *run) reason(err error) (string, bool) {
	reason, final := reasonOf(err)

	switch {
	case !final && !r.exhausted(err):
		return "", false
	case errors.Is(err, forge.ErrUntrustedCommit):
		return reason, true
	case r.unrecorded && r.job.Spec.Delivery == job.DeliveryDirectPush:
		// Nobody can undo a push. A person who sends the edit again must know.
		return fmt.Sprintf("the result of the direct push is not known: its commit can be on the branch. "+
			"Search the branch for the trailer %q before you send the edit again.",
			job.TrailerJob+": "+string(r.job.ID)), true
	case !final:
		return fmt.Sprintf("an error of the server stopped the write-back %d times. Ask an operator to read the log.",
			r.tries()), true
	default:
		return reason, true
	}
}

func (r *run) finish(ctx context.Context, o job.Outcome) error {
	if err := r.s.cfg.Claimer.Finish(ctx, r.claim, o); err != nil {
		return fmt.Errorf("end the write-back of the job %s: %w", r.job.ID, err)
	}

	return nil
}

// waits returns the time that the run waits in the queue after err. It returns
// false when a different rule ends the claim: a security failure or a cancel. A
// lost claim cannot wait, because Postpone refuses it.
func (r *run) waits(err error) (time.Duration, bool) {
	if errors.Is(err, forge.ErrUntrustedCommit) || r.canceled {
		return 0, false
	}

	return waitOf(err)
}

// postpone gives the phase back until its share of the calls is free.
func (r *run) postpone(ctx context.Context, d time.Duration) error {
	r.s.cfg.Logger.InfoContext(ctx, "write-back waits for its share of the calls to the Git host",
		slog.String("job", string(r.job.ID)), slog.Duration("wait", d))

	if err := r.s.cfg.Claimer.Postpone(ctx, r.claim, d, job.WaitGitHostBudget); err != nil {
		return fmt.Errorf("let the write-back of the job %s wait: %w", r.job.ID, err)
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
