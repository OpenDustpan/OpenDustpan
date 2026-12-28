package unitsettings

import (
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/identity"
)

// CollectionDefaults are the defaults that a collection sets for its units.
type CollectionDefaults struct {
	// Collection is the collection reference with its stable ID. It is the zero object
	// for a unit that is in no collection.
	Collection identity.Object
	// ApplyTiming is the apply timing of the units of the collection, or empty.
	ApplyTiming ApplyTiming
	// ForbidTimingOverride makes ApplyTiming the timing of each unit of the collection,
	// whatever the record of the unit holds. It needs an ApplyTiming. A namespace that
	// forbids overrides wins over it.
	ForbidTimingOverride bool
	// Version counts the writes of the defaults, from 1. It is 0 for a collection that
	// never set them.
	Version int64
	// UpdatedAt is the time of the last write, or the zero time.
	UpdatedAt time.Time
}

// Validate returns an error that wraps ErrInvalid for defaults that the server must not
// store.
func (d *CollectionDefaults) Validate() error {
	if !d.Collection.IsCollection() || d.Collection.CollectionID() == "" {
		return fmt.Errorf("%w: the defaults need a collection reference with a stable ID", ErrInvalid)
	}

	return d.CheckTiming()
}

// CheckTiming returns an error that wraps ErrInvalid for a bad timing of d, and for
// defaults that forbid overrides of no timing.
func (d *CollectionDefaults) CheckTiming() error { return d.timing().check() }

// Levels are the defaults above a unit, from the widest level to the narrowest. A store
// reads both levels in one transaction.
type Levels struct {
	Namespace  NamespaceDefaults
	Collection CollectionDefaults
}
