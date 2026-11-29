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
//   - A disable or a delete reads the scope in its transaction (see
//     loadBreakGlassSet). "before" is the enabled flag of its target (0 or 1),
//     and "after" is the count of the other enabled accounts of the scope.
type breakGlassSet struct {
	before int64
	after  int64
}

// newBreakGlassSet returns the set of one scope from the count of its working
// break-glass accounts before a change and the count that the change leaves.
func newBreakGlassSet(before, after int64) breakGlassSet {
	return breakGlassSet{before: before, after: after}
}

// EnabledBreakGlassReader reads, in the transaction of a write, the enabled
// break-glass accounts of the installation. The generated queries of the SQL
// adapters implement it.
type EnabledBreakGlassReader interface {
	// CountEnabledBreakGlassPrincipal returns 1 when id is an enabled
	// break-glass account of the installation, and 0 otherwise.
	CountEnabledBreakGlassPrincipal(ctx context.Context, id string) (int64, error)
	// CountOtherEnabledBreakGlassPrincipals returns the number of the enabled
	// break-glass accounts of the installation other than id.
	CountOtherEnabledBreakGlassPrincipals(ctx context.Context, id string) (int64, error)
}

// loadBreakGlassSet builds the set of a disable or a delete of the principal
// id from the rows of the scope in the transaction of the write. The "before"
// count is the read of id, and the "after" count is the read of the other
// enabled accounts of the scope, which the change of id does not end. The set
// does not depend on the order of the reads and the conditional write.
func loadBreakGlassSet(ctx context.Context, r EnabledBreakGlassReader, id string) (breakGlassSet, error) {
	enabled, err := r.CountEnabledBreakGlassPrincipal(ctx, id)
	if err != nil {
		return breakGlassSet{}, fmt.Errorf("select break-glass principal: %w", err)
	}

	others, err := r.CountOtherEnabledBreakGlassPrincipals(ctx, id)
	if err != nil {
		return breakGlassSet{}, fmt.Errorf("count the other enabled break-glass principals: %w", err)
	}

	return newBreakGlassSet(enabled, others), nil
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

// RequireNotLast reads the scope through r, in the transaction of a disable
// or a delete of id, and returns ErrNoWorkingBreakGlass when id is an enabled
// break-glass account and no other enabled account of the scope remains. It
// returns nil for a principal that is not one. It takes no count: the set
// comes from the reads.
//
// Defense in depth: the conditional write of the adapter refuses the same
// change in its own statement. This check counts the scope again, so it does
// not rely on that write or on the order of the call.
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
