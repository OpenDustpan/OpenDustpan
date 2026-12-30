package changehold

import (
	"strings"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/identity"
	"opendustpan.org/opendustpan/pkg/namespace"
	"opendustpan.org/opendustpan/pkg/stack"
)

// StackTarget returns the authorized reference for the live stack lock.
// The caller must compare the locked ID with the authorized ID as well.
func (r *Release) StackTarget() (stack.Ref, error) {
	if r == nil {
		return stack.Ref{}, identity.ErrUnauthenticated
	}
	project, name, ok := strings.Cut(r.Unit.UnitName(), "/")
	if !ok || !r.Unit.IsUnit() || r.Unit.Tool() != stack.InventoryTool ||
		r.Unit.Namespace() != r.Fence.Namespace || !KnownUnitID(r.Unit.UnitID()) {
		return stack.Ref{}, stack.ErrNotFound
	}

	return stack.ParseRef(r.Unit.Namespace().String(), project, name)
}

// StackRelease belongs to one transaction. Active is nil when no mutating
// update runs. A running update still needs its journal and revision checks.
type StackRelease struct {
	Active *stack.Update
	Ends   []Hold
	Entry  audit.Entry
}

// PrepareStack checks the locked stack even when no update runs. The caller
// must read active by that stack's ID in the transaction that holds the lock.
func (r *Release) PrepareStack(
	locked *stack.Stack, active *stack.Update, rows []Row, current namespace.Fence, now time.Time,
) (*StackRelease, error) {
	ref, err := r.StackTarget()
	if err != nil {
		return nil, err
	}
	if locked == nil || locked.ID.String() != r.Unit.UnitID() || locked.Ref != ref {
		return nil, stack.ErrNotFound
	}

	ends, entry, err := r.Prepare(rows, current, now)
	if err != nil {
		return nil, err
	}
	if active != nil {
		if err := r.CheckStackUpdate(locked, active, rows, current, now); err != nil {
			return nil, err
		}
	}

	return &StackRelease{Active: active, Ends: ends, Entry: entry}, nil
}
