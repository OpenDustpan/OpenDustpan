package changehold

import (
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// CheckStackUpdate checks ownership of a running mutating update. Read the
// candidate by the stable ID of the locked stack, with the current namespace
// fence and all holds in that transaction. A stack name alone can be reused.
// If there is no running update, there is no candidate to check.
//
// A match does not end the update. The caller must still prepare the release,
// preserve any pending journal and recheck the revision at the write.
func (r *Release) CheckStackUpdate(
	locked *stack.Stack, active *stack.Update, rows []Row, current namespace.Fence, now time.Time,
) error {
	if r == nil || locked == nil || active == nil {
		return ErrInvalid
	}
	if current != r.Fence || current.FailoverVersion < 1 {
		return namespace.ErrFenced
	}

	ref := locked.Ref
	u := Unit{
		ID: locked.ID.String(), Noun: "Stack", Namespace: ref.Namespace.String(),
		Name: ref.Project.String() + "/" + ref.Stack.String(),
	}
	if !r.matchesStack(&u, current) {
		return stack.ErrNotFound
	}
	if err := r.Request.CheckHolds(rows, u, now); err != nil {
		return err
	}
	if active.Ref != ref || !runningChange(active) {
		return ErrInvalid
	}

	return checkUpdateClaim(active, rows, current)
}

func (r *Release) matchesStack(u *Unit, current namespace.Fence) bool {
	return r.Unit.IsUnit() && r.Unit.Tool() == stack.InventoryTool &&
		r.Unit.Namespace() == current.Namespace && current.Namespace.String() == u.Namespace &&
		r.Unit.UnitName() == u.Name && KnownUnitID(u.ID) && r.Unit.UnitID() == u.ID
}

func runningChange(active *stack.Update) bool {
	_, idErr := stack.ParseUpdateID(active.ID.String())
	_, kindErr := stack.ParseUpdateKind(string(active.Kind))

	return idErr == nil && kindErr == nil && active.Status == stack.StatusRunning && active.Mutates()
}

func checkUpdateClaim(active *stack.Update, rows []Row, current namespace.Fence) error {
	// A restore can bring back the same operation and claim token. A hold
	// carries no historical fence to prove ownership across that boundary.
	if active.JobClaim.Fence != current.FailoverVersion {
		return stack.ErrUpdateConflict
	}

	matched := false
	for i := range rows {
		h := &rows[i].Hold
		if h.Ended() {
			continue
		}
		if h.OpenedAt.IsZero() {
			return ErrOpeningPending
		}
		if h.Job == active.JobID && h.Operation == active.JobClaim.Operation && h.Token == active.JobClaim.Token {
			matched = true
		}
	}
	if !matched {
		return stack.ErrUpdateConflict
	}

	return nil
}
