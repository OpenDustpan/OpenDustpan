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
// when any state version arrives, also the version of a failed update.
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

// Winner combines all ends of each change before comparing changes.
// Keeping only the previous winner would lose A's failure if B succeeds
// between A's failure and A's later success.
func Winner(ns namespace.ID, unit string, ends ...End) (Result, error) {
	const maxUnitIDLength = 64 // Same bound as the stored job body.
	if _, err := namespace.ParseID(ns.String()); err != nil || !ident.ValidSlug(unit, maxUnitIDLength) {
		return Result{}, ErrEvidence
	}

	results := make(map[Change]Result)
	for _, e := range ends {
		var ignored End
		if e == ignored {
			continue
		}
		if !e.validFor(ns, unit) {
			return Result{}, ErrEvidence
		}

		r, ok := results[e.change]
		if !ok || e.at.UnixMilli() > r.EndMS {
			r.EndMS = e.at.UnixMilli()
		}
		r.Change = e.change
		r.Failed = r.Failed || e.failed
		results[e.change] = r
	}

	return latest(results), nil
}

func (e End) validFor(ns namespace.ID, unit string) bool {
	return !e.invalid && e.ns == ns && e.unit == unit && !e.at.IsZero()
}

func latest(results map[Change]Result) Result {
	var best Result
	for _, r := range results {
		if best.Change.ID == "" || r.later(best) {
			best = r
		}
	}
	return best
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
