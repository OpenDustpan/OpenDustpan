package job

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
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
	// Live is what the job did in the data that the restore replaced, when a
	// change had begun there or when nobody can know that. It is nil for each
	// other job, and for a job that the restore did not end.
	Live *LiveJob
}

// LiveJob is what a job did when a restore replaced its data. The result of its
// change is not known.
type LiveJob struct {
	// State is a state that is not an end. It is empty when the stored record of
	// the job did not decode, so nobody knows what the job did.
	State State
	// Step is the step that had begun and that can change resources. It is
	// empty when the job had recorded no such step in the phase of the change.
	Step string
	// Branch is the branch of a write-back whose commit had begun, and empty for
	// each other job. The commit can exist there.
	Branch string
}

// ChangesNow reports whether j is running or canceling in a phase that changes
// resources, state or the code in git.
//
// A record that does not decode gives no Job, so its reader must count it as a
// change.
//
// Defense in depth: the store refuses a job whose current phase does not exist.
// This function counts such a job as a change, so that a damaged row never hides
// an apply.
func (j *Job) ChangesNow() bool {
	if j.State != StateRunning && j.State != StateCanceling {
		return false
	}

	return j.Current < 0 || j.Current >= len(j.Phases) || j.Phases[j.Current].Kind.Changes()
}

// LiveChange returns what j, a job of the data that a restore replaces, did to
// real resources or to the code in git. It returns nil for a job that ended, and
// for an open job that changes nothing now and began no change. A write-back
// that an executor gave back waits again, but its commit can exist.
func LiveChange(j *Job) *LiveJob {
	if j.State.Terminal() {
		return nil
	}

	live := &LiveJob{State: j.State, Step: "", Branch: ""}
	step, began := j.RestoreChangeStep()

	switch {
	// The intent is stored with the begin of the commit.
	case j.Intent != nil:
		live.Step, live.Branch = WriteBackStepCommit, j.Intent.Branch
	case j.Delivery != nil:
		live.Step, live.Branch = WriteBackStepCommit, j.Delivery.Branch
	case began:
		live.Step = step
	case !j.ChangesNow():
		return nil
	case j.Current < 0 || j.Current >= len(j.Phases):
		// Nobody knows which phase ran.
		live.State = ""
	default:
	}

	return live
}

// ChangeBegan reports whether the job had begun a change, or can have begun one
// because nobody can read its record. A job that only had the phase of the change
// began none: the begin of a step is stored before its process starts.
func (l *LiveJob) ChangeBegan() bool {
	return l != nil && (l.State == "" || l.Step != "")
}

// Validate returns ErrInvalid for a value that LiveChange does not return and
// that is not the value of a record that did not decode.
func (l *LiveJob) Validate() error {
	if *l == (LiveJob{State: "", Step: "", Branch: ""}) {
		return nil
	}

	if !slices.Contains(States(), l.State) || l.State.Terminal() {
		return fmt.Errorf("%w: the mark of a restore has no open live state", ErrInvalid)
	}

	if l.Branch != "" {
		return l.validateCommit()
	}

	if l.Step == "" {
		return nil
	}

	return ValidateStepName(l.Step)
}

// validateCommit checks the branch of l with the rules of an intent. Only a
// commit has a branch.
func (l *LiveJob) validateCommit() error {
	if l.Step != WriteBackStepCommit {
		return fmt.Errorf("%w: the mark of a restore has a branch and no commit", ErrInvalid)
	}

	if err := checkBounded("branch", l.Branch, maxBranchLen); err != nil {
		return err
	}

	if audit.ValidateReason(l.Branch) != nil {
		return fmt.Errorf("%w: the branch in the mark of a restore holds a control character", ErrInvalid)
	}

	return nil
}

// Validate returns ErrInvalid for a mark that no restore writes: a mark with
// no time, with a state that is not known or that ended, or with an ID that is
// too long or is not printable ASCII. The same is true for a live state
// that is not open, and for a live step or branch that is not valid.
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

	if m.Live != nil {
		return m.Live.Validate()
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
//
// live is what the job did in the data that the restore replaced, or nil. A
// change that began only there ends the job failed too: a job that ends
// canceled changed nothing. The reason of the backup comes first, because it
// says already that the result is not known.
func (j *Job) AfterRestore(live *LiveJob) (State, string) {
	if step, began := j.RestoreChangeStep(); began {
		return StateFailed, fmt.Sprintf("a restore ended this job during or after step %q, which can change "+
			"resources: the result is not known, so examine the resources of the unit before you start a new job", step)
	}

	// The intent is stored before the commit, so the commit can exist.
	if j.Intent != nil {
		const ended = "a restore ended this job during or after its commit"

		return StateFailed, boundedReason(
			fmt.Sprintf(ended+" on the branch %q: the result is not known. ", j.Intent.Branch)+afterCommit(j),
			ended+": the result is not known. "+afterCommit(j),
		)
	}

	if live != nil {
		return StateFailed, liveReason(j, live)
	}

	if j.State == StateRunning {
		return StateFailed, ReasonRestored
	}

	return StateCanceled, ReasonRestored
}

// boundedReason returns full, or short when full is not a valid reason of an audit
// entry. The name of a branch can make a reason too long.
func boundedReason(full, short string) string {
	if audit.ValidateReason(full) != nil {
		return short
	}

	return full
}

// liveReason returns the reason of the job j whose change ran, or can have run,
// only in the data that the restore replaced.
func liveReason(j *Job, live *LiveJob) string {
	next := "examine the resources of the unit before you start a new job"
	if j.Spec.Executor == ExecutorWriteBack {
		next = "examine the branch and the review request in git before you start a new job"
	}

	switch {
	case live.Branch != "":
		// The restored job has no intent, so the server cleans up nothing here.
		return boundedReason(
			fmt.Sprintf("a restore ended this job after its commit on the branch %q began: the result is not known. %s",
				live.Branch, searchTrailer(j)),
			"a restore ended this job after its commit began: the result is not known. "+
				"The field restored.live names the branch. "+searchTrailer(j),
		)
	case live.State == "":
		return "a restore ended this job: the record of the job in the data that the restore replaced does not decode, " +
			"so it is not known if a change ran: " + next
	case live.Step == "":
		return fmt.Sprintf("a restore ended this job: when the restore replaced the data, the job was %s in a phase "+
			"that changes resources, and had recorded no begin of a change: %s", live.State, next)
	default:
		return fmt.Sprintf("a restore ended this job: when the restore replaced the data, the job had begun step %q, "+
			"which makes a change: the result is not known, so %s", live.Step, next)
	}
}

// afterCommit tells what follows for the branch of the write-back j. The server
// cleans up after a review request. Nobody can undo a direct push.
func afterCommit(j *Job) string {
	if j.Spec.Delivery == DeliveryReviewRequest {
		return "The server closes the review request and deletes the branch, but it keeps the work of a person. " +
			"Read the field cleanup for the result"
	}

	return searchTrailer(j)
}

// searchTrailer tells how to find the commit of the write-back j.
func searchTrailer(j *Job) string {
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
