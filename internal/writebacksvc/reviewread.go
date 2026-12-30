package writebacksvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"opendustpan.org/opendustpan/internal/configedit"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
)

// WatchVersion is the version of the steps of job.KindReviewWatch.
const WatchVersion = 1

// reasonMergeSeen is the reason of the audit entry of a merge.
const reasonMergeSeen = "a person merged the review request"

// ReviewHost is the part of a forge connection that reads a review request and verifies
// the commit of a state version.
type ReviewHost interface {
	Reader
	Head(ctx context.Context, repo, ref string) (forge.Commit, error)
	Compare(ctx context.Context, repo, base, head string, limit int64) (forge.Comparison, error)
	FindReview(ctx context.Context, repo, branch, target string) (got forge.Review, own bool, err error)
}

// OpenReviewHost opens the forge connection id of a namespace. e is the entry for
// the audit of a refusal.
type OpenReviewHost func(ctx context.Context, e audit.Entry, ns namespace.Name, id string) (ReviewHost, error)

// WatchedJobs is the part of job.Store that the review watch uses.
type WatchedJobs interface {
	Get(ctx context.Context, id job.ID) (job.Job, error)
	List(ctx context.Context, f job.Filter) (job.Page, error)
	Apply(ctx context.Context, c job.Change, fence namespace.Fence, e []audit.Entry) (job.Job, error)
	SetVerification(
		ctx context.Context, id job.ID, r job.VerificationResult, fence namespace.Fence, e []audit.Entry,
	) error
}

// ReviewsConfig holds the dependencies of Reviews. Each field without a default is
// required.
type ReviewsConfig struct {
	Jobs       WatchedJobs
	Namespaces job.NamespaceReader
	OpenHost   OpenReviewHost
	// Ready returns an error when the installation takes no writes.
	Ready func(ctx context.Context) error
	// Principal is the identity of the watch. Authorizer decides, before each read of
	// the watch, whether it may do identity.ActionJobReconcile on the unit of the job.
	Principal  identity.Principal
	Authorizer identity.Authorizer
	// Audit takes the entry of a denial.
	Audit job.DenialAuditor
	// Now is the clock. Nil takes time.Now.
	Now func() time.Time
	// Sleep waits for d, or returns an error when ctx ends. Nil takes a timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// Logger is required.
	Logger *slog.Logger
}

// Reviews reads the review requests of write-back jobs. Read is the field Reviews of
// the job service and of the reconcile. Reviews also runs the operation
// job.KindReviewWatch, and the operation job.KindVerify.
type Reviews struct {
	cfg ReviewsConfig
	// renamed is the budget of each namespace for the events of repositories with a
	// different name than the one of the job.
	renamed *budget
}

// NewReviews returns the reader. It returns ErrConfig when a dependency is missing.
func NewReviews(cfg ReviewsConfig) (*Reviews, error) {
	if cfg.Jobs == nil || cfg.Namespaces == nil || cfg.OpenHost == nil || cfg.Ready == nil ||
		cfg.Principal.Subject == "" || cfg.Authorizer == nil || cfg.Audit == nil || cfg.Logger == nil {
		return nil, fmt.Errorf("%w: a dependency of the review reader is missing", ErrConfig)
	}

	if cfg.Now == nil {
		cfg.Now = time.Now
	}

	if cfg.Sleep == nil {
		cfg.Sleep = sleep
	}

	return &Reviews{cfg: cfg, renamed: newBudget(renamedPerWindow, errTooManyRenamed)}, nil
}

// Read returns the change that the review request of j makes, and false while it is
// open. It finds the review request from the branch in the intent of the job. A squash
// or a rebase makes a new commit, so the values in the files decide and not the commit.
func (s *Reviews) Read(ctx context.Context, j *job.Job) (job.Change, bool, error) {
	c, found, err := s.reviewChange(ctx, j)
	if err != nil {
		s.cfg.Logger.WarnContext(ctx, "the server could not read a review request", slog.String("job", string(j.ID)),
			slog.String("error_class", errorClass(err)))
	}

	return c, found, err
}

// outcome returns the change that the review request got makes to the job j with the
// edits e.
func (e *edits) outcome(ctx context.Context, get reader, j *job.Job, got *forge.Review) (job.Change, bool, error) {
	var none job.Change

	switch got.State {
	case forge.ReviewOpen:
		return none, false, nil
	case forge.ReviewClosed:
		return job.ReviewRejected(j, job.ReasonReviewClosed), true, nil
	case forge.ReviewMerged:
	default:
		return none, false, forge.Unavailable(0, "the Git host gave a review request with no known state")
	}

	if got.Target != e.ref {
		return job.ReviewRejected(j, job.ReasonReviewMismatched), true, nil
	}

	if err := checkMergeCommit(got); err != nil {
		return none, false, err
	}

	held, err := e.heldAt(ctx, get, got.MergeCommit)
	if err != nil {
		return none, false, err
	}

	if !held {
		return job.ReviewRejected(j, job.ReasonReviewMismatched), true, nil
	}

	return job.ReviewMerged(j, got.MergedAt), true, nil
}

// checkMergeCommit checks the commit of a merged review request.
//
// Defense in depth: the port gives a commit for each merge. This check stays so that an
// answer without one never counts as a merge.
func checkMergeCommit(got *forge.Review) error {
	if forge.ValidateCommitID(got.MergeCommit) != nil {
		return forge.Unavailable(0, "the Git host gave a merge with no commit")
	}

	return nil
}

// heldAt reports whether the files at commit have the values of the edits.
func (e *edits) heldAt(ctx context.Context, get reader, commit string) (bool, error) {
	for i := range e.files {
		f := &e.files[i]

		now, err := get(ctx, e.repo, commit, f.path)
		if err != nil {
			return false, err
		}

		if !f.heldBy(now) {
			return false, nil
		}
	}

	return true, nil
}

// heldBy reports whether the content now has the values of f: the edit changes
// nothing in it. A file that cannot take the edit, for example one that is not
// valid or has an encrypted value, does not have the values.
func (f *fileEdit) heldBy(now []byte) bool {
	want, err := configedit.Apply(f.format, now, f.keys)

	return err == nil && bytes.Equal(now, want)
}

// Kind returns the durable kind of the watch: one read after the delivery, because
// a person can merge before the job records its review request.
func (s *Reviews) Kind() durable.KindSpec {
	return durable.KindSpec{
		Kind: job.KindReviewWatch, Version: WatchVersion, MinVersion: WatchVersion,
		EndStuck: nil,
		Steps: []durable.Step{
			{Name: "read-review", Run: func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
				id, ok := job.WatchedJob(sc.Operation.Key)
				if !ok {
					return nil, durable.Permanent(fmt.Errorf("%w: the operation %s names no job", job.ErrInvalid,
						sc.Operation.ID))
				}

				return nil, s.Watch(ctx, id)
			}},
		},
	}
}

// Watch reads the review request of the job id one time and applies what a person
// did with it. An error means that a retry can help.
func (s *Reviews) Watch(ctx context.Context, id job.ID) error {
	_, err := s.readEnd(ctx, id)

	return err
}

// readEnd is Watch. It returns false when the Git host says that the review request is
// open.
func (s *Reviews) readEnd(ctx context.Context, id job.ID) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()

	if err := s.cfg.Ready(ctx); err != nil {
		return false, fmt.Errorf("ask for the state of the installation: %w", err)
	}

	j, err := s.cfg.Jobs.Get(ctx, id)
	if err != nil {
		return false, fmt.Errorf("read the job of a review request: %w", err)
	}

	if !j.WaitsForReview() {
		return true, nil
	}

	// The fence comes before the read, so a namespace that moved meanwhile refuses the
	// change.
	ns, err := s.cfg.Namespaces.GetNamespace(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		return false, fmt.Errorf("read the namespace of a review request: %w", err)
	}

	allowed, err := s.authorize(ctx, &j, ns.Fence())
	if err != nil || !allowed {
		return true, err
	}

	c, found, err := s.Read(ctx, &j)
	if err != nil || !found {
		return false, err
	}

	reason := c.Reason
	if c.Event == job.EventMerged {
		reason = reasonMergeSeen
	}

	if _, err = s.cfg.Jobs.Apply(ctx, c, ns.Fence(), []audit.Entry{s.entry(&j, reason)}); err != nil {
		return false, fmt.Errorf("record the end of the review request: %w", err)
	}

	return true, nil
}

// reviewChange asks the Git host for the review request of j.
func (s *Reviews) reviewChange(ctx context.Context, j *job.Job) (job.Change, bool, error) {
	var none job.Change

	if j.Intent == nil || j.Delivery == nil || !j.WaitsForReview() {
		return none, false, fmt.Errorf("%w: the job waits for no review request", job.ErrInvalid)
	}

	e, err := newEdits(&j.Spec)
	if err != nil {
		return none, false, err
	}

	host, err := s.cfg.OpenHost(ctx, s.entry(j, "the server cannot open the connection"), j.Spec.Unit.Namespace(),
		j.Spec.Location.Connection)
	if err != nil {
		return none, false, fmt.Errorf("open the Git host connection: %w", err)
	}

	got, err := s.findReview(ctx, host, e, j)
	if err != nil {
		return none, false, err
	}

	return e.outcome(ctx, readerOf(host), j, &got)
}

// findReview asks host for the review request of j, and checks the answer.
func (s *Reviews) findReview(ctx context.Context, host ReviewHost, e *edits, j *job.Job) (forge.Review, error) {
	var none forge.Review

	got, _, err := host.FindReview(ctx, e.repo, j.Intent.Branch, e.ref)
	if err != nil {
		return none, fmt.Errorf("find the review request: %w", err)
	}

	// Defense in depth: the port returns only a review request of this branch in this
	// repository. This check stays so that an adapter with a wrong filter cannot end
	// the job with the review request of a different change.
	if got.Branch != j.Intent.Branch || got.FromFork() {
		return none, forge.Unavailable(0, "the Git host gave a different review request")
	}

	if got.State == forge.ReviewMerged {
		// The time comes from the Git host. A time that never happened means that the
		// answer is wrong.
		if err = j.Delivery.CheckMergeTime(got.MergedAt, s.cfg.Now()); err != nil {
			return none, forge.Unavailable(0, "the Git host gave a merge with a wrong time")
		}
	}

	return got, nil
}

// authorize reports whether the watch may change j. A denial writes an audit entry and
// ends the watch: a cancel or the expiry reads the review request later.
func (s *Reviews) authorize(ctx context.Context, j *job.Job, fence namespace.Fence) (bool, error) {
	p := s.cfg.Principal

	err := s.cfg.Authorizer.Authorize(ctx, p, identity.ActionJobReconcile, j.Spec.Unit)
	if err == nil {
		return true, nil
	}

	// An authorizer that cannot decide gives no permission. A retry can help.
	if !errors.Is(err, identity.ErrDenied) {
		return false, fmt.Errorf("authorize the read of the review request: %w", err)
	}

	e := s.entry(j, fmt.Sprintf("denied: %s may not %s", p.Subject, identity.ActionJobReconcile))
	e.Outcome = audit.OutcomeDenied

	if _, err = s.cfg.Audit.Append(ctx, fence, e); err != nil {
		return false, fmt.Errorf("record the denial of the review watch: %w", err)
	}

	return false, nil
}

func (s *Reviews) entry(j *job.Job, reason string) audit.Entry {
	spec := &j.Spec

	return audit.Entry{
		At: s.cfg.Now().UTC(), Namespace: spec.Unit.Namespace(), Subject: s.cfg.Principal.Subject,
		IDPSubject: "", TokenID: "", Action: string(identity.ActionJobReconcile), Object: spec.Unit.String(),
		Version: "", ValuePath: "", ValueCount: nil,
		Changes: []audit.Change{
			changeOf("repository", spec.Location.Repository), changeOf("connectionId", spec.Location.Connection),
			changeOf("branch", j.Intent.Branch),
		},
		SourceIP: "", UserAgent: "", Channel: audit.ChannelAPI, Kind: audit.KindChange,
		Outcome: audit.OutcomeSuccess, RequestID: "", ObjectID: spec.Unit.UnitID(), PrevHash: "", Hash: "",
		Sequence: 0, FenceVersion: 0, PrincipalKind: audit.PrincipalKindService, JobID: string(j.ID),
		Reason: reason, Origin: nil,
	}
}
