package principal

import (
	"context"
	"fmt"
)

// breakGlassSet holds two counts of working break-glass accounts, as one
// write knows them: a count before the change, and the count that the change
// leaves. The meaning of the counts depends on the write:
//   - A restore passes the two counts of the scope, which it reads from the
//     live and the staged data.
//   - A disable or a delete does not count the scope. "before" is the enabled
//     flag of its target (0 or 1), and "after" is 0. The 0 is correct only
//     because the conditional write matched no row (see loadBreakGlassSet).
type breakGlassSet struct {
	before int64
	after  int64
}

// newBreakGlassSet returns the set of one scope from the count of its working
// break-glass accounts before a change and the count that the change leaves.
func newBreakGlassSet(before, after int64) breakGlassSet {
	return breakGlassSet{before: before, after: after}
}

// EnabledBreakGlassReader reads, in the transaction of a write, whether a
// principal is an enabled break-glass account of the installation. The
// generated queries of the SQL adapters implement it.
type EnabledBreakGlassReader interface {
	// CountEnabledBreakGlassPrincipal returns 1 when id is an enabled
	// break-glass account of the installation, and 0 otherwise.
	CountEnabledBreakGlassPrincipal(ctx context.Context, id string) (int64, error)
}

// loadBreakGlassSet builds the set of a disable or a delete of the principal
// id after the conditional write changed no row. The set does not count the
// other accounts of the scope. The "after" count is 0 because of the
// precondition: the conditional write keeps an enabled account only when no
// other enabled account exists in the transaction, so a kept account is the
// last one. The "before" count is the count that the read of id returns.
//
// Precondition: call it only after the conditional write matched no row. A
// call before that write, or after a write that changed a row, refuses each
// enabled account, also when another enabled account remains.
func loadBreakGlassSet(ctx context.Context, r EnabledBreakGlassReader, id string) (breakGlassSet, error) {
	enabled, err := r.CountEnabledBreakGlassPrincipal(ctx, id)
	if err != nil {
		return breakGlassSet{}, fmt.Errorf("select break-glass principal: %w", err)
	}

	return newBreakGlassSet(enabled, 0), nil
}

// requireNotLast returns ErrNoWorkingBreakGlass when a disable or a delete
// would end the last enabled account: the set held an account, and the change
// leaves none. It is the only check of a disable or a delete.
func (s breakGlassSet) requireNotLast() error {
	if s.before > 0 && s.after < 1 {
		return ErrNoWorkingBreakGlass
	}

	return nil
}

// RequireNotLast reads id through r, in the transaction of a write that
// changed no row, and returns ErrNoWorkingBreakGlass when id is an enabled
// break-glass account that the write kept as the last one. It returns nil for
// a principal that is not one. It takes no count: the set comes from the read.
//
// Precondition: the caller calls it only after its conditional disable or
// delete matched no row. The conditional write decides whether another
// enabled account remains; this function does not count the scope. The
// conformance case with two enabled accounts in principaltest proves this
// order for each adapter.
func RequireNotLast(ctx context.Context, r EnabledBreakGlassReader, id string) error {
	set, err := loadBreakGlassSet(ctx, r, id)
	if err != nil {
		return err
	}

	return set.requireNotLast()
}

// requireFloor returns ErrNoWorkingBreakGlass when a restore lowers the count
// of working accounts of the scope below FloorWorkingPaths. A change that does
// not lower the count is allowed, even below the floor, so that an
// installation can recover.
func (s breakGlassSet) requireFloor() error {
	if s.after < s.before && s.after < FloorWorkingPaths {
		return ErrNoWorkingBreakGlass
	}

	return nil
}

// CheckBreakGlassFloor returns ErrNoWorkingBreakGlass when a restore lowers the
// count of working break-glass accounts of one scope from before to after
// below FloorWorkingPaths. It stays exported because the restore of each SQL
// adapter lives in another package and reads the two counts from the live and
// the staged data of its own connection; the restore is the only caller.
func CheckBreakGlassFloor(before, after int64) error {
	return newBreakGlassSet(before, after).requireFloor()
}
