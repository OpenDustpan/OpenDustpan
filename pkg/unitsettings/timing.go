package unitsettings

import (
	"errors"
	"fmt"
)

// ApplyTiming says when an apply of a review request can run.
type ApplyTiming string

// The apply timings.
const (
	// ApplyPostMerge applies after the merge, from the default branch. It is the
	// default.
	ApplyPostMerge ApplyTiming = "post-merge"
	// ApplyPreMerge can apply before the merge, from the branch of the review
	// request.
	ApplyPreMerge ApplyTiming = "pre-merge"
)

// ErrOverrideForbidden reports an apply timing that differs from the one of a wider
// level that forbids overrides. The error is an *OverrideError.
var ErrOverrideForbidden = errors.New("the apply timing cannot differ from a wider level")

// OverrideError names the level that forbids an override, and its apply timing.
type OverrideError struct {
	Level  Origin
	Timing ApplyTiming
}

// Error implements error.
func (e *OverrideError) Error() string {
	return fmt.Sprintf("%s: the level %s sets %s and forbids overrides", ErrOverrideForbidden, e.Level, e.Timing)
}

// Unwrap returns ErrOverrideForbidden.
func (e *OverrideError) Unwrap() error { return ErrOverrideForbidden }

// Valid reports whether t is a known apply timing. An empty timing is not one.
func (t ApplyTiming) Valid() bool { return t == ApplyPostMerge || t == ApplyPreMerge }

// Check returns an error that wraps ErrInvalid for a timing that is neither empty nor
// a known one.
func (t ApplyTiming) Check() error {
	if t != "" && !t.Valid() {
		return fmt.Errorf("%w: the apply timing must be %q or %q", ErrInvalid, ApplyPostMerge, ApplyPreMerge)
	}

	return nil
}

// CheckTiming returns an error that wraps ErrInvalid for a bad timing of d, and for
// defaults that forbid overrides of no timing.
func (d NamespaceDefaults) CheckTiming() error {
	if err := d.ApplyTiming.Check(); err != nil {
		return err
	}

	if d.ForbidTimingOverride && d.ApplyTiming == "" {
		return fmt.Errorf("%w: set an apply timing to forbid overrides of it", ErrInvalid)
	}

	return nil
}

// CheckOverride returns an *OverrideError when next sets an apply timing that d
// forbids. old is the record that next replaces, or nil. A timing that old holds
// already is no new override: d can forbid it after the write of old, and a write of
// another field must not fail then. Resolve does not use such a timing. A store calls
// CheckOverride in the transaction of the write, with the defaults that it reads there.
func CheckOverride(old, next *Settings, d NamespaceDefaults) error {
	unchanged := old != nil && old.ApplyTiming == next.ApplyTiming
	if next.ApplyTiming == "" || unchanged || !d.ForbidTimingOverride || next.ApplyTiming == d.ApplyTiming {
		return nil
	}

	return &OverrideError{Level: OriginNamespaceDefault, Timing: d.ApplyTiming}
}

// resolveTiming returns the effective apply timing. The widest level that forbids
// overrides wins. Else the level closest to the unit wins.
func resolveTiming(unit ApplyTiming, d NamespaceDefaults) Field[ApplyTiming] {
	switch {
	case d.ForbidTimingOverride && d.ApplyTiming != "":
		return Field[ApplyTiming]{Value: d.ApplyTiming, Origin: OriginNamespaceDefault}
	case unit != "":
		return Field[ApplyTiming]{Value: unit, Origin: OriginUnit}
	case d.ApplyTiming != "":
		return Field[ApplyTiming]{Value: d.ApplyTiming, Origin: OriginNamespaceDefault}
	default:
		return Field[ApplyTiming]{Value: ApplyPostMerge, Origin: OriginBuiltIn}
	}
}
