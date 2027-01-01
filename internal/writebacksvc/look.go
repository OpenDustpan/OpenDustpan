package writebacksvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// The reasons why a branch stays. A job and an audit entry show them.
const (
	reasonMerged     = "a person merged the review request as commit "
	reasonUntrusted  = "a commit with the trailer of the job is not from the server, so the branch stays as evidence"
	reasonPushed     = "the head of the branch is not the commit of the job, so a person pushed to it"
	reasonPerson     = "the branch has an open review request that a different account opened"
	reasonTarget     = "the branch has an open review request into a different target branch"
	reasonMoved      = "a person pushed to the branch during the delete"
	reasonRefused    = "the Git host refused the delete of the branch"
	reasonRepository = "the Git host does not show the repository or the target branch, so the branch can still exist"
	reasonConnection = "the Git host connection cannot do the cleanup, so the branch can still exist"
	reasonNoAnswer   = "the Git host did not answer, so the branch can still exist"
	reasonServer     = "the server could not do the cleanup, so the branch can still exist"
)

// look is one look at the Git host for one job.
type look struct {
	c     *Cleaner
	job   *job.Job
	fence namespace.Fence
	host  CleanupHost
	// reopened is true after the Git host refused the credential and the look opened
	// the connection again. The next refusal is final.
	reopened bool
}

// run does the look and records its result. An error means that a retry can
// help.
func (l *look) run(ctx context.Context) error {
	err := l.c.cfg.Ready(ctx)
	if err != nil {
		return fmt.Errorf("ask for the state of the installation: %w", err)
	}

	allowed, err := l.authorize(ctx)
	if err != nil || !allowed {
		return err
	}

	err = l.open(ctx)
	if err != nil {
		return l.failed(ctx, "open the Git host connection", err)
	}

	review, own, err := l.review(ctx)
	if err != nil {
		return l.failed(ctx, "find the review request", err)
	}

	if review.State == forge.ReviewMerged {
		reason := reasonMerged + review.MergeCommit

		return l.keep(ctx, reason, l.entry("the cleanup changed nothing: "+reason))
	}

	commit, err := l.commit(ctx)
	if err != nil {
		return l.noCommit(ctx, err)
	}

	if review.State == forge.ReviewOpen {
		if reason := l.hold(&review, own); reason != "" {
			return l.keep(ctx, reason, l.entry("the cleanup changed nothing: "+reason))
		}

		if commit != "" {
			err = l.closeReview(ctx, &review)
		}
	}

	if err != nil {
		return l.failed(ctx, "close the review request", err)
	}

	return l.branch(ctx, commit)
}

// open opens the connection of the job.
func (l *look) open(ctx context.Context) error {
	host, err := l.c.cfg.OpenHost(ctx, l.entry("the cleanup cannot open the connection"), l.job.Spec.Unit.Namespace(),
		l.job.Spec.Location.Connection)
	if err != nil {
		return err
	}

	l.host = host

	return nil
}

// ask calls the Git host with fn. When the Git host refuses the credential, it
// opens the connection again and calls fn one more time, one time for each look.
// The server keeps an open connection and its tokens for some time, and the Git
// host can end a token earlier.
func (l *look) ask(ctx context.Context, fn func() error) error {
	err := fn()
	if !errors.Is(err, forge.ErrAuth) || l.reopened {
		return err
	}

	l.reopened = true

	if openErr := l.open(ctx); openErr != nil {
		return openErr
	}

	return fn()
}

// head returns the commit at the head of the branch ref.
func (l *look) head(ctx context.Context, ref string) (forge.Commit, error) {
	var c forge.Commit

	err := l.ask(ctx, func() error {
		var headErr error

		c, headErr = l.host.Head(ctx, l.repo(), ref)

		return headErr
	})

	return c, err
}

// noCommit records why the search for the commit of the job gave an error.
func (l *look) noCommit(ctx context.Context, err error) error {
	if !errors.Is(err, forge.ErrUntrustedCommit) {
		return l.failed(ctx, "find the commit of the job", err)
	}

	e := l.entry("the cleanup changed nothing: " + reasonUntrusted)
	e.Kind, e.Outcome = audit.KindSecurity, audit.OutcomeDenied
	e.Changes = append(e.Changes, untrustedChanges(err)...)

	return l.keep(ctx, reasonUntrusted, e)
}

// hold returns why the open review request and its branch stay, or an empty
// text. A review request of a person can hide the one of the job, and the delete
// of the branch would close it. The job opened its own one into the ref of its
// location, so a person changed any other target.
func (l *look) hold(review *forge.Review, own bool) string {
	switch {
	case !own:
		return reasonPerson
	case review.Target != l.job.Spec.Location.Ref:
		return reasonTarget
	default:
		return ""
	}
}

// authorize asks whether the principal of the cleanup may change the unit. A
// denial is recorded, and nothing calls the Git host.
func (l *look) authorize(ctx context.Context) (bool, error) {
	p := l.c.cfg.Principal

	err := l.c.cfg.Authorizer.Authorize(ctx, p, identity.ActionJobCleanUp, l.job.Spec.Unit)
	if err == nil {
		return true, nil
	}

	// An authorizer that cannot decide gives no permission. A retry can help.
	if !errors.Is(err, identity.ErrDenied) {
		return false, fmt.Errorf("authorize the cleanup: %w", err)
	}

	reason := fmt.Sprintf("denied: %s may not %s", p.Subject, identity.ActionJobCleanUp)
	e := l.entry(reason)
	e.Outcome = audit.OutcomeDenied

	return false, l.unseen(ctx, reason, e)
}

// review returns the review request of the branch, and whether the account of the
// connection opened it. The zero Review, which has no state, means that there is
// none.
func (l *look) review(ctx context.Context) (forge.Review, bool, error) {
	var (
		none, got forge.Review
		own       bool
	)

	err := l.ask(ctx, func() error {
		var findErr error

		got, own, findErr = l.host.FindReview(ctx, l.repo(), l.job.Intent.Branch, l.job.Spec.Location.Ref)

		return findErr
	})
	if errors.Is(err, forge.ErrNotFound) {
		return none, false, nil
	}

	if err != nil {
		return none, false, fmt.Errorf("find: %w", err)
	}

	// Defense in depth: the port returns only a review request of this branch in
	// this repository. This check stays so that an adapter with a wrong filter
	// cannot make the cleanup close a different review request.
	if got.Branch != l.job.Intent.Branch || got.FromFork() {
		return none, false, forge.Unavailable(0, "the Git host gave a different review request")
	}

	return got, own, nil
}

// commit returns the ID of the commit of the job on its branch, or an empty ID.
func (l *look) commit(ctx context.Context) (string, error) {
	var c forge.Commit

	j := l.job

	err := l.ask(ctx, func() error {
		var findErr error

		c, findErr = l.host.FindCommit(ctx, l.repo(), j.Intent.Branch, forge.Delivery{
			Trailer: job.TrailerJob + ": " + string(j.ID), Base: j.Spec.Location.Revision, Branch: j.Intent.Branch,
			Changes: j.Intent.Changes,
		}, searchSince(j))

		return findErr
	})
	if errors.Is(err, forge.ErrNotFound) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("find: %w", err)
	}

	return c.ID, nil
}

// searchSince returns the time from which a search for the commit of j starts:
// clockSkew before the first claim of its deliver phase. A job can wait days for
// an approval, and a search from its start would read too many commits.
func searchSince(j *job.Job) time.Time {
	since := j.CreatedAt

	// Current is past the last phase after the deliver phase finished.
	for i := range j.Phases {
		p := &j.Phases[i]
		if p.Kind == job.PhaseDeliver && !p.StartedAt.IsZero() {
			since = p.StartedAt
		}
	}

	return since.Add(-clockSkew)
}

// closeReview writes why, and closes the review request. A person who merges at
// the same time wins: the next try sees the merge.
func (l *look) closeReview(ctx context.Context, review *forge.Review) error {
	// The record comes first, so the Git host never has a change with no entry.
	start := l.entry("the job ended with the state " + string(l.job.State) + ": the close of its review request starts")
	start.Changes = append(start.Changes, changeOf("reviewRequest", review.ID))

	err := l.set(ctx, job.CleanupClosing, "", start)
	if err != nil {
		return err
	}

	err = l.ask(ctx, func() error {
		_, commentErr := l.host.UpsertComment(ctx, l.repo(), review.ID, forge.CommentRequest{
			Marker: commentMarker,
			Body: fmt.Sprintf("OpenDustpan closes this review request, because its job %s ended with the state %s.",
				l.job.ID, l.job.State),
		})

		return commentErr
	})

	// A connection without the permission for comments, or a locked
	// conversation, does not stop the cleanup. The audit entry says why too.
	if err != nil && !final(err) {
		return fmt.Errorf("comment: %w", err)
	}

	if err != nil {
		l.c.cfg.Logger.WarnContext(ctx, "write-back cleanup wrote no comment", slog.String("job", string(l.job.ID)),
			slog.String("error", durable.ErrorClass(err)))
	}

	err = l.ask(ctx, func() error { return l.host.CloseReview(ctx, l.repo(), review.ID) })
	if errors.Is(err, forge.ErrConflict) {
		return forge.Unavailable(0, "the review request merged during the cleanup")
	}

	if err != nil && !errors.Is(err, forge.ErrNotFound) {
		return fmt.Errorf("close: %w", err)
	}

	return nil
}

// branch deletes the branch when its head is the commit of the job or the base
// commit. The Git host makes a new branch at the base commit, so a refused
// commit leaves a branch with nothing in it.
func (l *look) branch(ctx context.Context, commit string) error {
	head, err := l.head(ctx, l.job.Intent.Branch)
	if errors.Is(err, forge.ErrNotFound) {
		if l.job.Cleanup != nil && l.job.Cleanup.State == job.CleanupDeleting {
			return l.gone(ctx, job.CleanupDeleted)
		}

		return l.gone(ctx, job.CleanupAbsent)
	}

	if err != nil {
		return l.failed(ctx, "read the branch", err)
	}

	if head.ID != l.job.Spec.Location.Revision && (commit == "" || head.ID != commit) {
		return l.keep(ctx, reasonPushed, l.entry("the cleanup deleted no branch: "+reasonPushed))
	}

	return l.remove(ctx, head.ID)
}

// remove deletes the branch at the commit head.
func (l *look) remove(ctx context.Context, head string) error {
	// The record comes first, so a stop after the delete loses nothing.
	start := l.entry("the job ended with the state " + string(l.job.State) + ": the delete of its branch starts")
	start.Changes = append(start.Changes, changeOf("commit", head))

	if err := l.set(ctx, job.CleanupDeleting, "", start); err != nil {
		return err
	}

	err := l.ask(ctx, func() error { return l.host.DeleteBranch(ctx, l.repo(), l.job.Intent.Branch, head) })

	switch {
	case err == nil:
		return l.set(ctx, job.CleanupDeleted, "")
	case errors.Is(err, forge.ErrNotFound):
		return l.gone(ctx, job.CleanupDeleted)
	case errors.Is(err, forge.ErrConflict):
		return l.keep(ctx, reasonMoved, l.refused(reasonMoved))
	case final(err):
		return l.keep(ctx, reasonRefused, l.refused(reasonRefused))
	default:
		return fmt.Errorf("delete the branch: %w", err)
	}
}

// gone records that the Git host has no branch of the job. The Git host gives
// the same answer for a repository that it does not show, so the target branch
// must answer first. After the record of a start, the branch counts as deleted.
func (l *look) gone(ctx context.Context, result job.CleanupState) error {
	_, err := l.head(ctx, l.job.Spec.Location.Ref)
	if errors.Is(err, forge.ErrNotFound) {
		return l.unseen(ctx, reasonRepository, l.entry("the cleanup cannot see the branch: "+reasonRepository))
	}

	if err != nil {
		return l.failed(ctx, "read the target branch", err)
	}

	return l.set(ctx, result, "")
}

// failed records an error that a retry cannot pass, or returns it for a retry.
func (l *look) failed(ctx context.Context, what string, err error) error {
	if !final(err) {
		return fmt.Errorf("%s: %w", what, err)
	}

	l.c.cfg.Logger.WarnContext(ctx, "write-back cleanup stopped", slog.String("job", string(l.job.ID)),
		slog.String("call", what), slog.String("error", durable.ErrorClass(err)))

	e := l.entry("the cleanup stopped: " + reasonConnection)
	e.Outcome = audit.OutcomeFailure

	return l.unseen(ctx, reasonConnection, e)
}

// gaveUp records that the last try failed with the error cause.
func (l *look) gaveUp(ctx context.Context, cause error) error {
	reason := reasonServer
	if errors.Is(cause, forge.ErrUnavailable) || errors.Is(cause, context.DeadlineExceeded) {
		reason = reasonNoAnswer
	}

	e := l.entry("the cleanup stopped: " + reason)
	e.Outcome = audit.OutcomeFailure

	return l.unseen(ctx, reason, e)
}

// unseen records that the branch stays, after a look that did not see it. A
// branch that the server deleted before stays deleted in the job, because the
// look tells nothing about it. The entry e is written in both cases.
func (l *look) unseen(ctx context.Context, reason string, e audit.Entry) error {
	j, err := l.c.cfg.Jobs.Get(ctx, l.job.ID)
	if err != nil {
		return fmt.Errorf("read the job of a cleanup: %w", err)
	}

	if j.Cleanup != nil && j.Cleanup.State == job.CleanupDeleted {
		if _, auditErr := l.c.cfg.Audit.Append(ctx, l.fence, e); auditErr != nil {
			return fmt.Errorf("record the look of a cleanup: %w", auditErr)
		}

		return nil
	}

	return l.keep(ctx, reason, e)
}

func (l *look) keep(ctx context.Context, reason string, e audit.Entry) error {
	return l.set(ctx, job.CleanupKept, reason, e)
}

// set stores a result with its entries. The store writes the entries only when
// the result changes the job.
func (l *look) set(ctx context.Context, s job.CleanupState, reason string, e ...audit.Entry) error {
	c := job.Cleanup{State: s, Reason: reason, At: l.c.cfg.Now().UTC()}
	if err := l.c.cfg.Jobs.SetCleanup(ctx, l.job.ID, c, l.fence, e); err != nil {
		return fmt.Errorf("record the cleanup of the job %s: %w", l.job.ID, err)
	}

	return nil
}

func (l *look) repo() string { return l.job.Spec.Location.Repository }

// final reports whether a retry cannot pass err.
func final(err error) bool {
	if errors.Is(err, forge.ErrUnavailable) {
		return false
	}

	for _, target := range []error{
		forge.ErrAuth, forge.ErrRefused, forge.ErrUnsupported, forge.ErrInvalid, forge.ErrTooLarge,
		forge.ErrNotFound, forge.ErrConnectionNotFound,
	} {
		if errors.Is(err, target) {
			return true
		}
	}

	return false
}

func changeOf(key, value string) audit.Change {
	return audit.Change{Key: key, Old: nil, New: value, Layer: "", TakesEffect: ""}
}

func (l *look) refused(reason string) audit.Entry {
	e := l.entry("the delete of the branch changed nothing: " + reason)
	e.Outcome = audit.OutcomeFailure

	return e
}

// entry returns the audit entry of the cleanup for the unit of the job.
func (l *look) entry(reason string) audit.Entry {
	spec := &l.job.Spec

	return audit.Entry{
		At: l.c.cfg.Now().UTC(), Namespace: spec.Unit.Namespace(), Subject: l.c.cfg.Principal.Subject,
		IDPSubject: "", TokenID: "", Action: string(identity.ActionJobCleanUp), Object: spec.Unit.String(),
		Version: "", ValuePath: "", ValueCount: nil,
		Changes: []audit.Change{
			changeOf("repository", spec.Location.Repository), changeOf("connectionId", spec.Location.Connection),
			changeOf("branch", l.job.Intent.Branch),
		},
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: spec.Unit.UnitID(), PrevHash: "", Hash: "",
		Sequence: 0, FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: string(l.job.ID),
		Reason: reason, Origin: nil,
	}
}
