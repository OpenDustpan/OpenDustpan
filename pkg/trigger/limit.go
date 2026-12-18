package trigger

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/graph"
)

// LimitError identifies which save limit the new row would exceed. The
// response contains only the effective limit and never a stored row.
type LimitError struct {
	Followers bool
	Limit     int
}

func (r *LimitError) Error() string {
	if r.Followers {
		return fmt.Sprintf(
			"the follower limit for this source is %d: remove a follower or ask an administrator to raise the limit",
			r.Limit,
		)
	}
	return fmt.Sprintf(
		"the trigger limit for this unit is %d: remove a trigger or ask an administrator to raise the limit",
		r.Limit,
	)
}

// Unwrap identifies a limit refusal as an invalid save.
func (r *LimitError) Unwrap() error { return ErrInvalid }

// errUsage reports a LimitUsage that no correct reader gives. A check that gets
// one refuses the save: it cannot know whether the save stays under the limits.
var errUsage = errors.New("the read of the trigger limits gave a limit that is not positive or a negative count")

// LimitUsage is one read of the effective trigger limits and of the saved
// rows that count against them.
type LimitUsage struct {
	// UnitLimit is the effective limit on the triggers of one unit.
	UnitLimit int
	// UnitCount is the number of all saved triggers of the unit, also the
	// triggers that are off.
	UnitCount int64
	// SourceLimit is the effective limit on the followers of one source.
	SourceLimit int
	// SourceCount is the number of all saved follows triggers of the source,
	// also the triggers that are off. It is 0 for a zero source.
	SourceCount int64
}

// LimitReader reads the live trigger limits and the counts that a save
// checks, outside the write transaction. The service and the HTTP adapter use
// it for a check before the write. Two saves at the same time can both pass
// such a check, so Store.Put checks the limits again in its write transaction,
// and that check decides.
type LimitReader interface {
	// LimitUsage returns the effective limits of the installation (the stored
	// value, or the default when no value is stored), the number of saved
	// triggers of unit, and the number of saved follows triggers whose source
	// is source. A zero source gives SourceCount 0.
	//
	// It returns:
	//   - ErrInvalid when unit fails validation, or when source is not zero and
	//     fails validation or is in another namespace than unit;
	//   - an error when a stored limit is not a positive whole number, or when
	//     a read fails.
	//
	// It does not check access.
	LimitUsage(ctx context.Context, unit, source graph.Unit) (LimitUsage, error)
}

// CheckLimits returns a *LimitError when a save of t would exceed a limit in
// u. old is the saved trigger that t replaces, and nil for a new trigger. A new
// trigger takes a slot of its unit. A follows trigger that is new, or that
// names another source than old, takes a slot of its source. A save that takes
// no new slot passes, also when the count is above a lowered limit.
//
// It returns an error that is not a *LimitError when u holds a limit that is
// not positive or a negative count: the save is refused, because the check
// cannot decide.
func CheckLimits(u LimitUsage, t, old *Trigger) error {
	if u.UnitLimit <= 0 || u.SourceLimit <= 0 || u.UnitCount < 0 || u.SourceCount < 0 {
		return errUsage
	}

	if old == nil && u.UnitCount >= int64(u.UnitLimit) {
		return &LimitError{Followers: false, Limit: u.UnitLimit}
	}

	if t.Kind != KindFollows || (old != nil && old.Source == t.Source) {
		return nil
	}

	if u.SourceCount >= int64(u.SourceLimit) {
		return &LimitError{Followers: true, Limit: u.SourceLimit}
	}

	return nil
}

// LimitSource returns the source unit whose followers a save of t counts: the
// source of a follows trigger, and the zero unit for any other kind.
func LimitSource(t *Trigger) graph.Unit {
	if t.Kind != KindFollows {
		return graph.Unit{Namespace: "", Tool: "", ID: ""}
	}

	return t.Source
}
