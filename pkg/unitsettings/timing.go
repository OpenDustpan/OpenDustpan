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
func (d NamespaceDefaults) CheckTiming() error { return d.timing().check() }

// timingLevel is the apply timing of one level, with its flag against overrides.
type timingLevel struct {
	timing  ApplyTiming
	forbids bool
}

func (d NamespaceDefaults) timing() timingLevel {
	return timingLevel{timing: d.ApplyTiming, forbids: d.ForbidTimingOverride}
}

func (d *CollectionDefaults) timing() timingLevel {
	return timingLevel{timing: d.ApplyTiming, forbids: d.ForbidTimingOverride}
}

// check returns an error that wraps ErrInvalid for a timing that is not known, and for a
// level that forbids overrides of no timing.
func (l timingLevel) check() error {
	if err := l.timing.Check(); err != nil {
		return err
	}

	if l.forbids && l.timing == "" {
		return fmt.Errorf("%w: set an apply timing to forbid overrides of it", ErrInvalid)
	}

	return nil
}

// forbidding returns the widest level of l that forbids overrides, or nil.
func (l *Levels) forbidding() *OverrideError {
	switch {
	case l.Namespace.ForbidTimingOverride && l.Namespace.ApplyTiming != "":
		return &OverrideError{Level: OriginNamespaceDefault, Timing: l.Namespace.ApplyTiming}
	case l.Collection.ForbidTimingOverride && l.Collection.ApplyTiming != "":
		return &OverrideError{Level: OriginCollectionDefault, Timing: l.Collection.ApplyTiming}
	default:
		return nil
	}
}

// CheckOverride returns an *OverrideError when next sets an apply timing that a level
// of l forbids. old is the record that next replaces, or nil. A timing that old holds
// already is no new override: a level can forbid it after the write of old, and a write
// of another field must not fail then. Resolve does not use such a timing. A store calls
// CheckOverride in the transaction of the write, with the levels that it reads there.
func CheckOverride(old, next *Settings, l *Levels) error {
	if old != nil && old.ApplyTiming == next.ApplyTiming {
		return nil
	}

	return l.forbidding().refuse(next.ApplyTiming)
}

// CheckCollectionOverride returns an *OverrideError when next sets an apply timing that
// the namespace defaults d forbid. old are the defaults that next replaces. As for
// CheckOverride, a timing that old holds already is no new override, and a store calls
// it in the transaction of the write.
func CheckCollectionOverride(old, next *CollectionDefaults, d NamespaceDefaults) error {
	if old.ApplyTiming == next.ApplyTiming {
		return nil
	}

	var above Levels

	above.Namespace = d

	return above.forbidding().refuse(next.ApplyTiming)
}

// refuse returns e when the new timing t differs from the one that the level of e sets. A
// nil e forbids nothing.
func (e *OverrideError) refuse(t ApplyTiming) error {
	if e == nil || t == "" || t == e.Timing {
		return nil
	}

	return e
}

// resolveTiming returns the effective apply timing. The widest level that forbids
// overrides wins. Else the level closest to the unit wins.
func resolveTiming(unit ApplyTiming, l *Levels) Field[ApplyTiming] {
	forbids := l.forbidding()

	switch {
	case forbids != nil:
		return Field[ApplyTiming]{Value: forbids.Timing, Origin: forbids.Level}
	case unit != "":
		return Field[ApplyTiming]{Value: unit, Origin: OriginUnit}
	case l.Collection.ApplyTiming != "":
		return Field[ApplyTiming]{Value: l.Collection.ApplyTiming, Origin: OriginCollectionDefault}
	case l.Namespace.ApplyTiming != "":
		return Field[ApplyTiming]{Value: l.Namespace.ApplyTiming, Origin: OriginNamespaceDefault}
	default:
		return Field[ApplyTiming]{Value: ApplyPostMerge, Origin: OriginBuiltIn}
	}
}
