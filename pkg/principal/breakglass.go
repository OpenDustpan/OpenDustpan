package principal

import (
	"context"
	"fmt"
)

// breakGlassSet is the set of working break-glass accounts of one scope, as
// one write reads it: the count of the accounts before the change, and the
// count that the change leaves. Only the constructors make one, so no rule
// sees a count that no read of the scope made.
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
// id after the conditional write changed no row. The conditional write keeps
// an account while no other enabled account exists, so the change would leave
// no account. The set holds the count that the read of id returns, and the
// count that the change leaves.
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
