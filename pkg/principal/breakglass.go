package principal

// breakGlassSet is the set of working break-glass accounts of one scope, as
// one write reads it: the count of the accounts before the change, and the
// count that the change leaves. Only newBreakGlassSet makes one, so no rule
// sees a count that no read of the scope made.
type breakGlassSet struct {
	before int64
	after  int64
}

// newBreakGlassSet returns the set of one scope from the count of its working
// break-glass accounts before a change and the count that the change leaves.
// It is the only constructor of a breakGlassSet.
func newBreakGlassSet(before, after int64) breakGlassSet {
	return breakGlassSet{before: before, after: after}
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
// below FloorWorkingPaths.
func CheckBreakGlassFloor(before, after int64) error {
	return newBreakGlassSet(before, after).requireFloor()
}
