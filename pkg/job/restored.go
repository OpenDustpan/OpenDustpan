package job

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/durable"
)

// ErrRestored reports a write by an executor to a job that a restore ended.
// The executor started before the restore. It is always wrapped together with
// ErrClaimLost.
var ErrRestored = errors.New("a restore ended this job: stop the work and start a new job")

// maxRestoreID is the longest ID of a restore in a RestoreMark, in bytes.
const maxRestoreID = 128

// RestoreMark is the mark of the restore on a job: the job had not ended in
// the backup that the restore applied.
type RestoreMark struct {
	// Restore is the ID of the restore, or empty for a restore with no record.
	Restore string
	// At is the time of the swap, by the clock of the database.
	At time.Time
	// State is the state of the job in the backup. It is never a terminal state.
	State State
}

// Validate returns ErrInvalid for a mark that no restore writes: a mark with
// no time, with a state that is not known or that ended, or with an ID that is
// too long or is not printable ASCII.
func (m *RestoreMark) Validate() error {
	if m.At.IsZero() {
		return fmt.Errorf("%w: the mark of a restore has no time", ErrInvalid)
	}

	if !slices.Contains(States(), m.State) || m.State.Terminal() {
		return fmt.Errorf("%w: the mark of a restore has no open state", ErrInvalid)
	}

	if len(m.Restore) > maxRestoreID {
		return fmt.Errorf("%w: the restore ID of a mark is longer than %d bytes", ErrInvalid, maxRestoreID)
	}

	for i := range len(m.Restore) {
		if c := m.Restore[i]; c <= ' ' || c > '~' {
			return fmt.Errorf("%w: the restore ID of a mark is not printable ASCII", ErrInvalid)
		}
	}

	return nil
}

// RestoreChangeStep returns the name of the first step of j outside a deliver
// phase that can have changed resources and has a recorded begin under any
// claim, and false when no such step began. A recorded step that the job does
// not have counts too. The end of the step does not matter: with no result of
// the phase, nobody knows how far the change came. ChangeBegan is stricter: it
// also counts a phase with no record of a step. A restore does not use it,
// because the phase of a job that waits for a runner has no record and did not
// start.
func (j *Job) RestoreChangeStep() (string, bool) {
	for i := range j.Phases {
		p := &j.Phases[i]
		if p.Kind == PhaseDeliver {
			continue
		}

		for k := range p.Steps {
			name := p.Steps[k].Name
			if s, ok := stepNamed(j.Spec.Steps, name); !ok || s.ChangesResources {
				return name, true
			}
		}
	}

	return "", false
}

// EndsAtRestore reports whether a restore ends j. It ends each job that had
// not ended in the backup and that could change real resources or the code in
// git with no new act of a person: an apply, a destroy and a write-back. A
// write-back job that waits for its state version stays: its change is in git,
// and nothing dispatches it. A plan, a drift check and a refresh stay: a
// refresh writes only what really exists.
func (j *Job) EndsAtRestore() bool {
	if j.State.Terminal() || j.State == StateAwaitingState || !j.Spec.Changes() {
		return false
	}

	return j.Spec.Executor == ExecutorWriteBack || j.Spec.Operation != OperationRefresh
}

// AfterRestore returns the state and the reason of a job that EndsAtRestore
// reports. A job with a step that changes resources and began ends failed,
// because nobody knows how far the change came. The same is true for a
// write-back whose commit began. Any other running job ends
// failed, because its phase did not finish. The rest ends canceled.
func (j *Job) AfterRestore() (State, string) {
	if step, began := j.RestoreChangeStep(); began {
		return StateFailed, fmt.Sprintf("a restore ended this job during or after step %q, which can change "+
			"resources: the result is not known, so examine the resources of the unit before you start a new job", step)
	}

	// The intent is stored before the commit, so the commit can exist.
	if j.Intent != nil {
		return StateFailed, fmt.Sprintf("a restore ended this job during or after its commit on the branch %q: "+
			"the result is not known. ", j.Intent.Branch) + afterCommit(j)
	}

	if j.State == StateRunning {
		return StateFailed, ReasonRestored
	}

	return StateCanceled, ReasonRestored
}

// afterCommit tells what follows for the branch of the write-back j. The server
// cleans up after a review request. Nobody can undo a direct push.
func afterCommit(j *Job) string {
	if j.Spec.Delivery == DeliveryReviewRequest {
		return "The server closes the review request and deletes the branch, but it keeps the work of a person. " +
			"Read the field cleanup for the result"
	}

	return fmt.Sprintf("Search the branch for the trailer %q before you start a new job", TrailerJob+": "+string(j.ID))
}

// EndedByRestore reports whether a restore ended j. A job that only has the
// mark of a restore, and that ended later, gives false.
func (j *Job) EndedByRestore() bool {
	if j.Restored == nil || !j.State.Terminal() {
		return false
	}

	before := *j
	before.State = j.Restored.State

	return before.EndsAtRestore()
}

// LostClaim returns the refusal of a write by an executor to j, whose phase
// the executor does not hold now. It wraps ErrClaimLost and
// durable.ErrClaimLost, and also ErrRestored when a restore ended the job.
func LostClaim(j *Job) error {
	err := fmt.Errorf("%w: %w: job %s is %s at phase %d", ErrClaimLost, durable.ErrClaimLost, j.ID, j.State, j.Current)
	if j.EndedByRestore() {
		return fmt.Errorf("%w: %w", ErrRestored, err)
	}

	return err
}
