package changehold

import (
	"math"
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

// StackReleaseInput is the transaction state that PrepareStackWithRecovery
// checks for one stack release.
type StackReleaseInput struct {
	Active  *stack.Update
	Rows    []Row
	Current namespace.Fence
	Now     time.Time
	Files   []RecoveryFile
}

// PrepareStack checks the locked stack even when no update runs. The caller
// must read active by that stack's ID in the transaction that holds the lock.
func (r *Release) PrepareStack(
	locked *stack.Stack, active *stack.Update, rows []Row, current namespace.Fence, now time.Time,
) (*StackRelease, error) {
	return r.PrepareStackWithRecovery(locked, StackReleaseInput{
		Active: active, Rows: rows, Current: current, Now: now, Files: nil,
	})
}

// PrepareStackWithRecovery is PrepareStack with the recovery file
// dispositions read in the same transaction.
func (r *Release) PrepareStackWithRecovery(
	locked *stack.Stack, in StackReleaseInput,
) (*StackRelease, error) {
	ref, err := r.StackTarget()
	if err != nil {
		return nil, err
	}
	if locked == nil || locked.ID.String() != r.Unit.UnitID() || locked.Ref != ref {
		return nil, stack.ErrNotFound
	}

	ends, entry, err := r.PrepareWithRecovery(in.Rows, in.Current, in.Now, in.Files)
	if err != nil {
		return nil, err
	}
	if in.Active != nil {
		if err := r.CheckStackUpdate(locked, in.Active, in.Rows, in.Current, in.Now); err != nil {
			return nil, err
		}
	}

	return &StackRelease{Active: in.Active, Ends: ends, Entry: entry}, nil
}

// CanceledUpdate prepares the running writer checked by PrepareStack for
// the store's revision compare-and-swap. Follow stack.Update.cancel: keep the
// digest for retries, but expire the lease. The transaction must still refuse
// unbuilt journal batches before it commits the end of the update.
func (p *StackRelease) CanceledUpdate() (stack.Update, error) {
	if p == nil || p.Active == nil || !runningChange(p.Active) ||
		p.Active.Revision < 1 || p.Active.Revision == math.MaxInt64 ||
		p.Active.ReadAt.IsZero() || !p.Active.ReadAt.Equal(p.Entry.At) || !p.Active.EndedAt.IsZero() {
		return stack.Update{}, ErrInvalid
	}
	u := *p.Active
	u.Status = stack.StatusCanceled
	u.EndedAt = u.ReadAt
	u.Lease.ExpiresAt = time.Time{}
	u.Revision++

	return u, nil
}
