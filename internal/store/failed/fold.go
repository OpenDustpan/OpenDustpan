// Package failed computes the inventory failure result from retained ends.
// Store adapters must bind rows to the live unit under the fence before
// classification. Database writes, atomic reconciliation with both writers,
// backup and inventory filtering remain pending.
package failed

import (
	"errors"
	"time"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/pkg/job"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// ErrEvidence means an eligible end is malformed or belongs to another unit.
var ErrEvidence = errors.New("invalid change evidence for unit")

// Change distinguishes a job and its linked updates from a standalone
// update, even when the IDs have identical bytes.
type Change struct {
	ID  string
	Job bool
}

// Result retains the winning identity and time even on success.
// An empty ID means there was no eligible end.
type Result struct {
	Change Change
	EndMS  int64
	Failed bool
}

// End is one classified observation. The zero value contributes nothing.
type End struct {
	ns      namespace.ID
	unit    string
	change  Change
	at      time.Time
	failed  bool
	invalid bool
}

// FromJob uses the final state, including failures after a cancel request
// or a lost claim. Later edits to the job do not move the end. A write-back job
// is not a change: it delivers a commit, and the server ends it as succeeded
// when any state version arrives, also the version of a failed update. Each
// other executor counts, so that a new one cannot hide a failure.
func FromJob(j *job.Job) End {
	if j.Spec.Executor == job.ExecutorWriteBack || j.Spec.Purpose == job.PurposeDriftCheck ||
		(j.Spec.Operation != job.OperationApply && j.Spec.Operation != job.OperationDestroy) ||
		(j.State != job.StateFailed && j.State != job.StateSucceeded) {
		var ignored End
		return ignored
	}

	return End{
		ns: j.NamespaceID, unit: j.Spec.Unit.UnitID(),
		change: Change{ID: string(j.ID), Job: true}, at: j.StateChangedAt,
		failed: j.State == job.StateFailed, invalid: !job.ValidID(j.ID),
	}
}

// FromUpdate needs the stack of the stored row because Update.Ref alone
// cannot distinguish a deleted stack from one recreated under the same name.
func FromUpdate(s *stack.Stack, u *stack.Update) End {
	if u.DryRun || (u.Status != stack.StatusFailed && u.Status != stack.StatusSucceeded) {
		var ignored End
		return ignored
	}
	if u.Kind != stack.KindUpdate && u.Kind != stack.KindDestroy && u.Kind != stack.KindImport {
		var ignored End
		return ignored
	}

	_, err := stack.ParseUpdateID(u.ID.String())
	change := Change{ID: u.ID.String(), Job: false}
	if u.JobID != "" {
		change = Change{ID: u.JobID, Job: true}
	}

	return End{
		ns: s.NamespaceID, unit: s.ID.String(), change: change, at: u.EndedAt,
		failed:  u.Status == stack.StatusFailed,
		invalid: err != nil || s.Ref != u.Ref || (change.Job && !job.ValidID(job.ID(change.ID))),
	}
}

// FromUnprovenUpdate is FromUpdate for an update whose linked job row is damaged
// or belongs to another unit. The job cannot tell its own result, so the change
// counts as failed at the end of the update.
func FromUnprovenUpdate(s *stack.Stack, u *stack.Update) End {
	end := FromUpdate(s, u)
	var ignored End
	if end != ignored {
		end.failed = true
	}
	return end
}

// JobRow holds the columns of a job row whose body does not decode.
type JobRow struct {
	Namespace      namespace.ID
	Unit           string
	ID             job.ID
	State          job.State
	StateChangedAt time.Time
}

// FromDamagedJob uses the columns of a damaged job row. The operation is
// unknown, so a failed row counts: a hidden failure is worse than one too many.
// A row in each other state gives no end.
func FromDamagedJob(r *JobRow) End {
	if r.State != job.StateFailed {
		var ignored End
		return ignored
	}
	return End{
		ns: r.Namespace, unit: r.Unit, change: Change{ID: string(r.ID), Job: true},
		at: r.StateChangedAt, failed: true, invalid: !job.ValidID(r.ID),
	}
}

// Merge returns the winner after one change of the unit ended again. stored is
// the winner so far, and folded is the Winner of all retained ends of that one
// change. The answer equals the Winner of all ends of the unit.
func Merge(stored, folded Result) Result {
	if stored.Change == folded.Change {
		// Evidence that is damaged later must not take a known failure or a
		// later time away.
		folded.EndMS = max(folded.EndMS, stored.EndMS)
		folded.Failed = folded.Failed || stored.Failed
		return folded
	}
	// An empty result has the time 0, so each real one is later.
	if folded.later(stored) {
		return folded
	}
	return stored
}

// Fold rebuilds one unit from a stream of retained ends. Keep one result
// per change, because a later end can bring a losing change back into first
// place. Use NewFold for each unit.
type Fold struct {
	ns      namespace.ID
	unit    string
	changes map[Change]Result
	best    Result
}

// NewFold binds a rebuild to the stable IDs of one unit.
func NewFold(ns namespace.ID, unit string) (*Fold, error) {
	const maxUnitIDLength = 64 // Same bound as the stored job body.
	if _, err := namespace.ParseID(ns.String()); err != nil || !ident.ValidSlug(unit, maxUnitIDLength) {
		return nil, ErrEvidence
	}
	var empty Result
	return &Fold{ns: ns, unit: unit, changes: make(map[Change]Result), best: empty}, nil
}

// Add returns the winner so far. A refused end leaves the fold unchanged
// and returns no result. The caller can log the error and continue.
func (f *Fold) Add(e End) (Result, error) {
	if f.changes == nil || e.Check(f.ns, f.unit) != nil {
		return Result{}, ErrEvidence
	}
	var ignored End
	if e == ignored {
		return f.best, nil
	}

	// Each change can only keep or advance its time. Only this change
	// can overtake the previous winner.
	r := f.changes[e.change]
	r.Change = e.change
	r.EndMS = max(r.EndMS, e.at.UnixMilli())
	r.Failed = r.Failed || e.failed
	f.changes[e.change] = r
	if r.Change == f.best.Change || r.later(f.best) {
		f.best = r
	}
	return f.best, nil
}

// Winner rebuilds one unit from all its ends. It returns no partial
// result if any end is invalid.
func Winner(ns namespace.ID, unit string, ends ...End) (Result, error) {
	f, err := NewFold(ns, unit)
	if err != nil {
		return Result{}, err
	}
	for _, e := range ends {
		if _, err := f.Add(e); err != nil {
			return Result{}, err
		}
	}
	return f.best, nil
}

// Check returns ErrEvidence when Winner would refuse e for the unit. The writers
// and the rebuild use it to leave out and log one bad row, so that it stops no
// completion and no restore. An ignored end passes.
func (e End) Check(ns namespace.ID, unit string) error {
	var ignored End
	if e == ignored {
		return nil
	}
	// A stored time of 0 is not the zero time of Go, and it is no end time.
	if e.invalid || e.ns != ns || e.unit != unit || e.at.UnixMilli() <= 0 {
		return ErrEvidence
	}
	return nil
}

func (r Result) later(other Result) bool {
	if r.EndMS != other.EndMS {
		return r.EndMS > other.EndMS
	}
	if r.Change.ID != other.Change.ID {
		return r.Change.ID > other.Change.ID
	}
	return r.Change.Job && !other.Change.Job
}
