package job

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/durable"
)

// DeliveryIntent is what a deliver phase is about to write. The transaction
// that records the begin of WriteBackStepCommit stores it, so the cleanup of a
// job that ends without a record of its delivery knows the branch and the
// commit, and never makes a branch name itself.
type DeliveryIntent struct {
	// Branch is the branch of the commit.
	Branch string
	// Changes is the digest of the changes, as the Git host port computes it.
	Changes string
}

// maxChangesLen is the longest digest of an intent.
const maxChangesLen = 128

// Validate returns an error that wraps ErrInvalid for an intent with no branch
// or no digest, or with a text that is too long or holds a control character.
func (i *DeliveryIntent) Validate() error {
	if err := checkBounded("branch", i.Branch, maxBranchLen); err != nil {
		return err
	}

	if err := checkBounded("digest", i.Changes, maxChangesLen); err != nil {
		return err
	}

	if audit.ValidateReason(i.Branch+i.Changes) != nil {
		return fmt.Errorf("%w: the branch and the digest of an intent cannot hold a control character", ErrInvalid)
	}

	return nil
}

// CleanupState tells what the cleanup of an ended write-back job did.
type CleanupState string

const (
	// CleanupClosing is stored before the close of the review request, with the
	// audit entry of the close.
	CleanupClosing CleanupState = "closing"
	// CleanupDeleting is stored before the delete of the branch, with the audit
	// entry of the delete. It changes to CleanupDeleted when the Git host
	// answers.
	CleanupDeleting CleanupState = "deleting"
	// CleanupDeleted means that the cleanup deleted the branch.
	CleanupDeleted CleanupState = "deleted"
	// CleanupAbsent means that the Git host had no branch of the job.
	CleanupAbsent CleanupState = "absent"
	// CleanupKept means that the branch stays. Cleanup.Reason tells why.
	CleanupKept CleanupState = "kept"
)

// Valid reports whether s is one of the states.
func (s CleanupState) Valid() bool {
	return slices.Contains(
		[]CleanupState{CleanupClosing, CleanupDeleting, CleanupDeleted, CleanupAbsent, CleanupKept},
		s,
	)
}

// Cleanup is the result of the operation of KindAbandon.
type Cleanup struct {
	State CleanupState
	// Reason tells why the branch stays. It is empty for each other state.
	Reason string
	// At is the time of the record. The store sets it.
	At time.Time
}

// Validate returns an error that wraps ErrInvalid for an unknown state, for a
// branch that stays with no reason, for a reason with another state, and for a
// reason that an audit entry cannot hold.
func (c *Cleanup) Validate() error {
	switch {
	case !c.State.Valid():
		return fmt.Errorf("%w: the cleanup state %q is not known", ErrInvalid, string(c.State))
	case (c.State == CleanupKept) != (c.Reason != ""):
		return fmt.Errorf("%w: a cleanup has a reason only when the branch stays", ErrInvalid)
	case audit.ValidateReason(c.Reason) != nil:
		return fmt.Errorf("%w: the reason of a cleanup is too long or holds a control character", ErrInvalid)
	default:
		return nil
	}
}

// NeedsAbandon reports whether j ended without success and can have left a
// branch or an open review request on the Git host. A claim of a phase is
// enough, and the deliver phase is the only one of a write-back, because the commit comes before the record of the
// delivery.
// A direct push stays, so it never needs an abandon.
func (j *Job) NeedsAbandon() bool {
	if j.Spec.Executor != ExecutorWriteBack || j.Spec.Delivery != DeliveryReviewRequest ||
		!j.State.Terminal() || j.State == StateSucceeded {
		return false
	}

	return slices.ContainsFunc(j.Phases, func(p Phase) bool { return p.Claims > 0 })
}

// pushUnknown reports whether a direct push of j began and has no record of its
// delivery and no record that it made no commit. Nobody can undo a push, so a cancel must not hide it.
func (j *Job) pushUnknown() bool {
	return j.Spec.Delivery == DeliveryDirectPush && j.Intent != nil && j.Delivery == nil && j.NoPush == nil
}

// withPush returns the reason of the end of j, and adds pushUnknownText when
// pushUnknown is true. Each end of a claimed job that its executor does not make
// uses it, because no executor then says what the push did. A reason that names the
// trailer already stays the same.
func (j *Job) withPush(reason string) string {
	if !j.pushUnknown() || strings.Contains(reason, trailerText(j.ID)) {
		return reason
	}

	return reason + "; " + pushUnknownText(j.ID)
}

// pushUnknownText tells what a person must do when nobody knows the result of
// the direct push of the job id.
func pushUnknownText(id ID) string {
	return fmt.Sprintf("the direct push began: its commit can be on the branch. "+
		"Search the branch for the trailer %s.", trailerText(id))
}

// trailerText returns the trailer of the commit of the job id in quotation marks.
func trailerText(id ID) string {
	return strconv.Quote(TrailerJob + ": " + string(id))
}

// deliveryUnknown returns the reason of a job that failed after a cancel, when the server
// does not know if its direct push or its review request is on the Git host. It is empty
// for each other job.
func (j *Job) deliveryUnknown() string {
	if j.pushUnknown() {
		return fmt.Sprintf("canceled after the direct push began. It is not known if the commit is on the branch. "+
			"Search the branch for the trailer %s.", trailerText(j.ID))
	}

	if j.Spec.Delivery != DeliveryReviewRequest || j.Intent == nil || j.Delivery != nil || !j.reviewBegan() {
		return ""
	}

	return fmt.Sprintf("canceled after the open of the review request began. It is not known if the review request "+
		"exists or is merged. Search the repository for a review request from the branch %s.", quotedBranch(j.Intent.Branch))
}

// maxQuotedBranch is the count of characters of a quoted branch that a reason names.
const maxQuotedBranch = maxBranchLen + 2

// quotedBranch returns the branch in quotation marks. The quotation can make a character
// longer, and a cut name leads a search to the wrong branch. So a name that is too long
// is not in the text.
func quotedBranch(branch string) string {
	if q := strconv.Quote(branch); utf8.RuneCountInString(q) <= maxQuotedBranch {
		return q
	}

	return "of the job"
}

// reviewBegan reports whether the open of the review request of j began.
func (j *Job) reviewBegan() bool {
	return slices.ContainsFunc(j.Phases, func(p Phase) bool {
		return p.Kind == PhaseDeliver && slices.ContainsFunc(p.Steps, func(r StepRecord) bool {
			return r.Name == WriteBackStepReview
		})
	})
}

// deliveredNow reports whether the current phase of j recorded its delivery. The commit
// or the review request is on the Git host, so the job waits for its state version, also
// after a cancel.
func (j *Job) deliveredNow() bool {
	return j.Delivery != nil && j.Current >= 0 && j.Current < len(j.Phases) && j.Phases[j.Current].Kind == PhaseDeliver
}

// AbandonKey returns the durable start key of the operation of KindAbandon of
// the job id that ended at the time ended. The time is part of the key, because a
// restore can bring back a job that did not end and keep the operation of its
// earlier end. The next end of that job then starts an operation of its own.
func AbandonKey(id ID, ended time.Time) string {
	return timedKey(id, KindAbandon, ended)
}

// AbandonedJob returns the job of the operation of KindAbandon with the start
// key key, and false for a key of another operation.
func AbandonedJob(key string) (ID, bool) {
	return jobOfTimedKey(key, KindAbandon)
}

// timedKey returns the start key of the operation of kind k of the job id that the event
// at the time at started.
func timedKey(id ID, k durable.Kind, at time.Time) string {
	return FollowUpKey(id, k) + "/" + strconv.FormatInt(at.UnixMilli(), 10)
}

// jobOfTimedKey returns the job of a key that timedKey made for the kind k, and false for
// a different key.
func jobOfTimedKey(key string, k durable.Kind) (ID, bool) {
	id, at, ok := strings.Cut(key, "/"+string(k)+"/")
	if _, err := strconv.ParseInt(at, 10, 64); err != nil {
		return "", false
	}

	return ID(id), ok && id != ""
}

// BeginCommitRecord applies the begin of WriteBackStepCommit with the intent in
// to j, at the time now. It reports whether j changed. The rules are the ones of
// RecordStore.BeginCommit.
func BeginCommitRecord(j *Job, k StepKey, in DeliveryIntent, now time.Time) (bool, error) {
	if err := in.Validate(); err != nil {
		return false, err
	}

	if j.NoPush != nil {
		return false, fmt.Errorf("%w: job %s has the record that its push made no commit", ErrInvalid, j.ID)
	}

	k.Name = WriteBackStepCommit

	changed, err := beginStep(j, k, now)
	if err != nil {
		return false, err
	}

	// A takeover makes the same bytes, so another intent is another commit.
	if j.Intent != nil && *j.Intent != in {
		return false, fmt.Errorf("%w: job %s has another intent for its commit", ErrConflict, j.ID)
	}

	if j.Intent == nil {
		j.Intent = &in
		changed = true
	}

	return changed, nil
}

// SetCleanupRecord records c as the cleanup of j, at the time now. It reports
// whether j changed. The rules are the ones of Store.SetCleanup.
func SetCleanupRecord(j *Job, c Cleanup, now time.Time) (bool, error) {
	if err := c.Validate(); err != nil {
		return false, err
	}

	if !j.NeedsAbandon() || j.Intent == nil {
		return false, fmt.Errorf("%w: job %s has nothing to clean up", ErrInvalid, j.ID)
	}

	if old := j.Cleanup; old != nil {
		if old.State == c.State && old.Reason == c.Reason {
			return false, nil
		}

		// A second look finds no branch after a delete. The job still says that
		// the server deleted it.
		if c.State == CleanupAbsent && (old.State == CleanupDeleting || old.State == CleanupDeleted) {
			return false, nil
		}
	}

	c.At = now
	j.Cleanup = &c

	return true, nil
}
