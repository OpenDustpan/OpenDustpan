package job

import (
	"fmt"
	"time"
	"unicode/utf8"

	"opendustpan.org/opendustpan/internal/ident"
)

// VerificationRule names the rule that showed that the commit of the closing state
// version holds the change of a job.
type VerificationRule string

// The rules, in the order in which the verify operation asks them.
const (
	// RuleDeliveredCommit: the commit of the state contains the delivered commit.
	RuleDeliveredCommit VerificationRule = "delivered-commit"
	// RuleMergeCommit: the commit of the state contains the commit that the Git host
	// names for the merge of the review request. A squash and a rebase make a new commit,
	// so the delivered commit is not in the branch.
	RuleMergeCommit VerificationRule = "merge-commit"
	// RuleContent: the files at the commit of the state have the values of the edits.
	RuleContent VerificationRule = "content"
)

// maxVerificationReason is the longest reason of a verification, in bytes.
const maxVerificationReason = 500

// VerificationNote says how the server came to the verification of a job: the rule that
// answered for a verified job, and the reason for each other one.
type VerificationNote struct {
	Rule   VerificationRule
	Reason string
}

// VerificationResult is what the verify operation found.
type VerificationResult struct {
	State Verification
	Note  VerificationNote
}

// Validate returns ErrInvalid for a result that is not possible: a state that is no
// result, a verified job with no known rule or with a reason, and any other result with a
// rule or with no reason.
func (r VerificationResult) Validate() error {
	if r.State == VerificationVerified {
		if r.Note.Reason != "" || !r.Note.Rule.valid() {
			return fmt.Errorf("%w: a verified job needs the rule that answered, and no reason", ErrInvalid)
		}

		return nil
	}

	if r.State != VerificationUnverified && r.State != VerificationUnknown {
		return fmt.Errorf("%w: %q is no result of a verification", ErrInvalid, r.State)
	}

	if r.Note.Rule != "" || !validReason(r.Note.Reason) {
		return fmt.Errorf(
			"%w: the verification %q needs a reason of 1 to %d bytes, and no rule",
			ErrInvalid, r.State, maxVerificationReason,
		)
	}

	return nil
}

func (r VerificationRule) valid() bool {
	return r == RuleDeliveredCommit || r == RuleMergeCommit || r == RuleContent
}

func validReason(s string) bool {
	return s != "" && len(s) <= maxVerificationReason && utf8.ValidString(s) && !ident.HasHidden(s)
}

// VerifiedJob returns the job of the operation of KindVerify with the start key key, and
// false for a key of another operation.
func VerifiedJob(key string) (ID, bool) {
	return jobOfTimedKey(key, KindVerify)
}

// VerifyKey returns the durable start key of the operation of KindVerify of the job id
// that a state version closed at the time closed. The time is part of the key for the
// reason that AbandonKey gives.
func VerifyKey(id ID, closed time.Time) string { return timedKey(id, KindVerify, closed) }

// SetVerificationRecord records r as the verification of j, and reports whether j changed.
// The rules are the ones of Store.SetVerification.
func SetVerificationRecord(j *Job, r VerificationResult) (bool, error) {
	if err := r.Validate(); err != nil {
		return false, err
	}

	if j.Closed == nil {
		return false, fmt.Errorf("%w: no state version closed the job %s", ErrInvalid, j.ID)
	}

	if j.Verification == r.State && j.VerificationNote != nil && *j.VerificationNote == r.Note {
		return false, nil
	}

	// A worker that lost its claim can be late. Its result does not replace a stored one.
	if j.Verification != VerificationPending {
		return false, fmt.Errorf("%w: the job %s has the verification %q", ErrConflict, j.ID, j.Verification)
	}

	note := r.Note
	j.Verification, j.VerificationNote = r.State, &note

	return true, nil
}
