package writebacksvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
	"opendustpan.org/opendustpan/pkg/forge"
	"opendustpan.org/opendustpan/pkg/job"
)

// VerifyVersion is the version of the steps of job.KindVerify.
const VerifyVersion = 1

// The reasons of a job that is not verified.
const (
	reasonNoCommit      = "the state version names no commit"
	reasonNoFullCommit  = "the state version names no full commit ID"
	reasonUnknownCommit = "the repository does not have the commit that the state version names"
	reasonNoEdits       = "the commit that the state version names does not have the edits"
	reasonUndecided     = "the Git host cannot compare the commits, and the files do not have the edits"
	reasonNoVerdict     = "the server got no answer from the Git host: "
	reasonNoConnection  = "the server cannot open the Git host connection of the job: "
	reasonBadJob        = "the server cannot read the edits of the job"
	reasonNoFiles       = "the server cannot read the files at the commit of the state"
)

// VerifyKind returns the durable kind that records whether the state version that closed
// a job came from a commit with the change of the job.
func (s *Reviews) VerifyKind() durable.KindSpec {
	return durable.KindSpec{
		Kind: job.KindVerify, Version: VerifyVersion, MinVersion: VerifyVersion,
		EndStuck: nil,
		Steps: []durable.Step{
			{Name: "verify", Run: func(ctx context.Context, sc durable.StepContext) ([]byte, error) {
				return nil, s.verify(ctx, &sc.Operation)
			}},
		},
	}
}

// verify records the verification of the job of op. An error means that a retry can
// help. The last try records that the server does not know.
func (s *Reviews) verify(ctx context.Context, op *durable.Operation) error {
	j, needed, err := s.closedJob(ctx, op)
	if err != nil || !needed {
		return err
	}

	// The fence comes before the read, so a namespace that moved meanwhile refuses the
	// result.
	ns, err := s.cfg.Namespaces.GetNamespace(ctx, j.Spec.Unit.Namespace())
	if err != nil {
		return fmt.Errorf("read the namespace of a verification: %w", err)
	}

	allowed, err := s.authorize(ctx, &j, ns.Fence())
	if err != nil || !allowed {
		return err
	}

	r, err := s.lastVerdict(ctx, &j, op.Failures)
	if err != nil {
		return err
	}

	e := []audit.Entry{s.entry(&j, auditReason(r))}
	if err = s.cfg.Jobs.SetVerification(ctx, j.ID, r, ns.Fence(), e); err != nil {
		return fmt.Errorf("record the verification: %w", err)
	}

	return nil
}

// closedJob returns the job of op, and whether it waits for its verification.
func (s *Reviews) closedJob(ctx context.Context, op *durable.Operation) (job.Job, bool, error) {
	var none job.Job

	id, ok := job.VerifiedJob(op.Key)
	if !ok {
		return none, false, durable.Permanent(fmt.Errorf("%w: the operation %s names no job", job.ErrInvalid, op.ID))
	}

	if err := s.ready(ctx); err != nil {
		return none, false, err
	}

	j, err := s.cfg.Jobs.Get(ctx, id)
	if err != nil {
		return none, false, fmt.Errorf("read the job of a verification: %w", err)
	}

	// Defense in depth: the store starts the operation only for a closed job, and
	// Store.SetVerification refuses a job with a result. This check stays so that an
	// operation of a wrong job never calls the Git host.
	return j, j.Verification == job.VerificationPending && j.Closed != nil && j.Delivery != nil && j.Intent != nil, nil
}

// lastVerdict is verdict after failures failed tries. When the last try gets no answer, the result is that the server
// does not know.
func (s *Reviews) lastVerdict(ctx context.Context, j *job.Job, failures int) (job.VerificationResult, error) {
	r, err := s.verdict(ctx, j)
	if err == nil {
		return r, nil
	}

	s.cfg.Logger.WarnContext(ctx, "the server could not verify a write-back", slog.String("job", string(j.ID)),
		slog.String("error_class", errorClass(err)))

	// A server that stops is no answer of the Git host, and the next try can ask.
	if ctx.Err() != nil || failures+1 < CleanupAttempts {
		return r, err
	}

	reason := reasonNoVerdict
	if _, ok := errors.AsType[*openError](err); ok {
		reason = reasonNoConnection
	}

	return notVerified(job.VerificationUnknown, reason+errorClass(err)), nil
}

// openError is a connection that the server could not open, so it made no call to the
// Git host.
type openError struct{ cause error }

func (e *openError) Error() string { return "open the Git host connection: " + e.cause.Error() }

func (e *openError) Unwrap() error { return e.cause }

func auditReason(r job.VerificationResult) string {
	if r.State == job.VerificationVerified {
		return "the commit of the state version has the change, by the rule " + string(r.Note.Rule)
	}

	return string(r.State) + ": " + r.Note.Reason
}

func verifiedBy(rule job.VerificationRule) job.VerificationResult {
	return job.VerificationResult{
		State: job.VerificationVerified, Note: job.VerificationNote{Rule: rule, Reason: ""},
	}
}

func notVerified(state job.Verification, reason string) job.VerificationResult {
	return job.VerificationResult{State: state, Note: job.VerificationNote{Rule: "", Reason: reason}}
}

// verdict asks the rules in their order. An error means that the Git host gave no answer.
func (s *Reviews) verdict(ctx context.Context, j *job.Job) (job.VerificationResult, error) {
	ctx, cancel := context.WithTimeout(ctx, lookTimeout)
	defer cancel()

	// The tool reports this commit, so it is untrusted: only a full commit ID goes to the
	// Git host.
	if j.Closed.Commit == "" {
		return notVerified(job.VerificationUnverified, reasonNoCommit), nil
	}

	if forge.ValidateCommitID(j.Closed.Commit) != nil {
		return notVerified(job.VerificationUnverified, reasonNoFullCommit), nil
	}

	var none job.VerificationResult

	// Another try reads the same job, so it cannot help.
	e, err := newEdits(&j.Spec)
	if err != nil {
		s.cfg.Logger.WarnContext(ctx, "the server cannot read the edits of a write-back",
			slog.String("job", string(j.ID)), slog.String("error_class", errorClass(err)))

		return notVerified(job.VerificationUnknown, reasonBadJob), nil
	}

	host, err := s.cfg.OpenHost(ctx, s.entry(j, "the server cannot open the connection"), j.Spec.Unit.Namespace(),
		j.Spec.Location.Connection)
	if err != nil {
		return none, &openError{cause: err}
	}

	v := &verification{s: s, host: host, e: e, job: j, undecided: false}

	return v.run(ctx)
}

// verification is one run of the rules.
type verification struct {
	s    *Reviews
	host ReviewHost
	e    *edits
	job  *job.Job
	// undecided is true when the Git host answered that it cannot compare two commits.
	undecided bool
}

func (v *verification) run(ctx context.Context) (job.VerificationResult, error) {
	var none job.VerificationResult

	held, err := v.contains(ctx, v.job.Delivery.Commit)
	if err != nil {
		return none, err
	}

	if held {
		return verifiedBy(job.RuleDeliveredCommit), nil
	}

	held, err = v.containsMerge(ctx)
	if err != nil {
		return none, err
	}

	if held {
		return verifiedBy(job.RuleMergeCommit), nil
	}

	return v.content(ctx)
}

// contains reports whether the commit of the state contains the commit id. A commit that
// the Git host does not have is in no other commit.
func (v *verification) contains(ctx context.Context, id string) (bool, error) {
	got, err := v.host.Compare(ctx, v.e.repo, id, v.job.Closed.Commit, 1)

	switch {
	case err == nil:
		return got.BaseIsAncestor, nil
	case errors.Is(err, forge.ErrNotFound):
		return false, nil
	case errors.Is(err, forge.ErrTooLarge), errors.Is(err, forge.ErrUnsupported):
		v.undecided = true

		return false, nil
	default:
		return false, fmt.Errorf("compare the commit of the state: %w", err)
	}
}

// containsMerge reports whether the commit of the state contains the commit of the merge
// that the Git host names in its answer to this server.
func (v *verification) containsMerge(ctx context.Context) (bool, error) {
	if v.job.Delivery.Delivery != job.DeliveryReviewRequest {
		return false, nil
	}

	got, err := v.s.findReview(ctx, v.host, v.e, v.job)
	if errors.Is(err, forge.ErrNotFound) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	if got.State != forge.ReviewMerged || got.Target != v.e.ref {
		return false, nil
	}

	if err := checkMergeCommit(&got); err != nil {
		return false, err
	}

	return v.contains(ctx, got.MergeCommit)
}

// content is the last rule: the values of the edits in the files.
func (v *verification) content(ctx context.Context) (job.VerificationResult, error) {
	var none job.VerificationResult

	held, err := v.e.heldAt(ctx, readerOf(v.host), v.job.Closed.Commit)

	switch {
	case errors.Is(err, forge.ErrNotFound):
		return v.missing(ctx)
	case errors.Is(err, job.ErrInvalid), errors.Is(err, forge.ErrTooLarge):
		return notVerified(job.VerificationUnknown, reasonNoFiles), nil
	case err != nil:
		return none, err
	case held:
		return verifiedBy(job.RuleContent), nil
	case v.undecided:
		return notVerified(job.VerificationUnknown, reasonUndecided), nil
	default:
		return notVerified(job.VerificationUnverified, reasonNoEdits), nil
	}
}

// missing is the result when the Git host does not find the commit of the state. A Git
// host answers "not found" also for a repository that the credential cannot see, so only
// a repository that answers has no such commit.
func (v *verification) missing(ctx context.Context) (job.VerificationResult, error) {
	if _, err := v.host.Head(ctx, v.e.repo, v.e.ref); err != nil {
		var none job.VerificationResult

		return none, fmt.Errorf("look for the repository of a verification: %w", err)
	}

	return notVerified(job.VerificationUnverified, reasonUnknownCommit), nil
}
