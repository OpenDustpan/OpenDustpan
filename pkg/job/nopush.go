package job

import (
	"context"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
)

// NoPushCause tells how the executor knows that a direct push made no commit.
type NoPushCause string

const (
	// NoPushNotSent means that the executor did not call the Git host for the commit.
	NoPushNotSent NoPushCause = "not-sent"
	// NoPushRefused means that the Git host or its connection refused each call for the
	// commit, and that a search of the branch after the last refusal found no commit of the job.
	NoPushRefused NoPushCause = "refused"
)

// Valid reports whether c is one of the causes.
func (c NoPushCause) Valid() bool { return c == NoPushNotSent || c == NoPushRefused }

// NoPush records that the direct push of a job began and made no commit. The store writes it
// in the transaction that ends the claim of the push, so only the holder of the live claim
// can write it.
type NoPush struct {
	Cause NoPushCause
	// Token is the token of the claim that began the push and wrote the record.
	Token int64
	// At is the time of the record. The store sets it.
	At time.Time
}

// checkNoPush returns ErrInvalid for an end with a NoPush that is unknown, or that is on the end of a
// success or of a refused claim.
func (e *OperationEnd) checkNoPush() error {
	if e.NoPush == "" || e.NoPush.Valid() && e.Kind != EndComplete && e.Refusal == "" && e.Avoid == nil {
		return nil
	}

	return fmt.Errorf("%w: the end of operation %s cannot say that a push made no commit", ErrInvalid,
		e.Claim.Operation)
}

// Validate returns an error that wraps ErrInvalid for an unknown cause, no token or no time.
func (n *NoPush) Validate() error {
	if !n.Cause.Valid() || n.Token <= 0 || n.At.IsZero() {
		return fmt.Errorf("%w: a record of no push needs a known cause, a token and a time", ErrInvalid)
	}

	return nil
}

// ValidateNoPush returns an error that wraps ErrInvalid when j has a NoPush that is not
// valid or that contradicts j: only an ended job whose direct push began under the claim of
// the record, and that has no delivery, can have one. A stored row is untrusted, so the store calls it for each row
// that it reads.
func (j *Job) ValidateNoPush() error {
	if j.NoPush == nil {
		return nil
	}

	if err := j.NoPush.Validate(); err != nil {
		return err
	}

	// The store writes the record in the end of the job, so a job that did not end has none.
	if !j.State.Terminal() || !j.openPush() || !j.onlyPushOf(j.NoPush.Token) {
		return fmt.Errorf("%w: job %s has no direct push that can have made no commit", ErrInvalid, j.ID)
	}

	return nil
}

// checkNoPush returns an error that wraps ErrInvalid unless the claim with token can say that
// the direct push of j made no commit. The claim must be the only one that began the commit:
// it does not know what a call of an earlier claim did. A commit step that ended made a commit.
func (j *Job) checkNoPush(token int64) error {
	if j.NoPush != nil || !j.openPush() || !j.onlyPushOf(token) {
		return fmt.Errorf("%w: claim %d of job %s cannot say that its push made no commit", ErrInvalid, token, j.ID)
	}

	return nil
}

// openPush reports whether j is a write-back with a direct push that began and has no delivery.
func (j *Job) openPush() bool {
	return j.Spec.Executor == ExecutorWriteBack && j.Spec.Delivery == DeliveryDirectPush && j.Intent != nil &&
		j.Delivery == nil
}

// onlyPushOf reports whether the current phase of j is a deliver phase whose commit step began
// under the claim with token only, and did not end.
func (j *Job) onlyPushOf(token int64) bool {
	if j.Current < 0 || j.Current >= len(j.Phases) || j.Phases[j.Current].Kind != PhaseDeliver {
		return false
	}

	began := false

	for i := range j.Phases[j.Current].Steps {
		s := &j.Phases[j.Current].Steps[i]
		if s.Name != WriteBackStepCommit {
			continue
		}

		if s.Token != token || !s.FinishedAt.IsZero() {
			return false
		}

		began = true
	}

	return began
}

// RecordNoPush sets j.NoPush when the end of c asks for it, at the time now of the store. The
// store calls it in the transaction of c, before the event moves the job. It accepts only
// EventRelease of a canceling job and EventPhaseFailed: a running job that is given back
// gets a next claim, which can push.
//
// Defense in depth: EndWithoutPush makes the same checks. They stay here so that a new caller
// of the store cannot write a false record. They do not rely on the claimer.
func RecordNoPush(j *Job, c *Change, now time.Time) error {
	if c.End == nil || c.End.NoPush == "" {
		return nil
	}

	if c.Event != EventPhaseFailed && (c.Event != EventRelease || j.State != StateCanceling) {
		return fmt.Errorf("%w: event %s of a job that is %s cannot record that a push made no commit", ErrInvalid,
			c.Event, j.State)
	}

	if err := j.checkNoPush(c.End.Claim.Token); err != nil {
		return err
	}

	n := NoPush{Cause: c.End.NoPush, Token: c.End.Claim.Token, At: now}
	if err := n.Validate(); err != nil {
		return err
	}

	j.NoPush = &n

	return nil
}

// EndWithoutPush records why the direct push of the claim pc made no commit, and ends the claim,
// in one transaction that is bound to pc and its fence. A canceling job ends canceled. Each
// other job ends failed with message, which must not be empty. The call does not stop when the
// context of the request ends.
//
// The caller must know the result of each call for the commit: it made none, or the Git host
// refused each one and a search after the last one found no commit. A call with no clear answer,
// and a search that failed, are no proof. The caller then uses Release or Finish, and the job
// says that the result is not known.
//
// It returns ErrInvalid, and changes nothing, for an unknown cause, for a job with no direct push
// that began, for a job with a delivery, and when another claim began the commit too. It returns
// ErrClaimLost when the claim is not live, and namespace.ErrFenced when the fence is stale.
//
// The method is not part of Claimer. The runner protocol gets a Claimer, so no runner can say that
// a push did not happen.
func (c *DurableClaimer) EndWithoutPush(
	ctx context.Context, pc PhaseClaim, cause NoPushCause, message string,
) error {
	if !cause.Valid() {
		return fmt.Errorf("%w: unknown cause %q of a push with no commit", ErrInvalid, string(cause))
	}

	if message == "" || audit.ValidateReason(message) != nil {
		return fmt.Errorf("%w: a push with no commit needs a message that a reason can hold", ErrInvalid)
	}

	ctx, cancel := endContext(ctx)
	defer cancel()

	return c.end(ctx, &pc, func(j *Job) (phaseEnd, error) {
		if err := j.checkNoPush(pc.Claim.Token); err != nil {
			return phaseEnd{}, err
		}

		pe := phaseEnd{
			event: EventPhaseFailed, reason: message, delivery: nil, wait: WaitNone, entries: nil,
			operation: OperationEnd{
				Claim: pc.Claim, Kind: EndFail, Refusal: "", Delay: 0, Avoid: nil, NoPush: "",
				Reported: false, LeaseLost: false, UnstoredState: nil,
				Failure: durable.Failure{Message: message, Final: true, RetryAfter: 0},
			},
		}

		if j.State == StateCanceling {
			// The rule of a canceling job reads the record that this end writes. Each other
			// change that began still fails the job.
			proven := *j
			proven.NoPush = &NoPush{Cause: cause, Token: pc.Claim.Token, At: j.UpdatedAt}
			pe = releaseEnd(&proven, pc.Phase, pc.Claim)
		}

		pe.operation.NoPush = cause

		return pe, nil
	})
}

// PushResult tells what the server knows about a direct push that began and has no delivery.
type PushResult string

const (
	// PushNotMade means that the job has the record NoPush.
	PushNotMade PushResult = "not-made"
	// PushNotKnown means that no record tells whether the commit is on the branch.
	PushNotKnown PushResult = "not-known"
)

// PushResult returns what the server knows about the direct push of an ended job, and why. It
// returns false for a job that did not end, for a job whose push did not begin, and for a job
// with a delivery.
func (j *Job) PushResult() (PushResult, string, bool) {
	switch {
	case !j.State.Terminal() || j.Spec.Delivery != DeliveryDirectPush || j.Intent == nil || j.Delivery != nil:
		return "", "", false
	case j.NoPush == nil:
		return PushNotKnown, fmt.Sprintf("The server has no record that tells if the commit is on the branch. "+
			"Search the branch for the trailer %q.", TrailerJob+": "+string(j.ID)), true
	case j.NoPush.Cause == NoPushRefused:
		return PushNotMade, "The Git host or its connection refused the commit, and a search of the branch found no " +
			"commit of this job.", true
	default:
		return PushNotMade, "The job stopped before the server sent the commit to the Git host.", true
	}
}
