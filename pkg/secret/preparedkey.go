package secret

import (
	"fmt"
	"time"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// PreparedItemKey is the item key of an item that no transaction stored yet.
// ItemSealer.PrepareItemKey makes it before the transaction that creates the
// item: the wrapped key blob is in the blob store already, and no record names
// it. The store writes only the record, in the fenced transaction that writes
// the item row. So no transaction waits for the blob store, and no record
// exists before its blob.
//
// It holds no raw key and no wrapped key. The zero value is not valid: every
// store refuses it.
type PreparedItemKey struct {
	// started is the time on the clock of the database before the blob write. The
	// store compares it with the same clock when it writes the record.
	started time.Time
	// deadline is the attempt deadline. It counts from before the blob write, on
	// the clock of the process.
	deadline time.Time
	key      ItemKey
	// ns is the namespace whose scope holds the blob. It is empty for a value
	// that NewPreparedItemKey made.
	ns namespace.ID
	// stored is true when a committed record of the item existed at the
	// prepare. key is then that record, and the prepare wrote no blob.
	stored bool
}

// NewPreparedItemKey returns the prepared key of the record k, whose attempt
// started at started and has the deadline deadline. It writes no blob. Only the sealer writes the blob of a
// key, so only the suites and the tests of a store call this function: a
// record that it leads to can name a blob that does not exist. It returns
// ErrInvalidItemRef for a record that no sealer makes: a reference, an ID or
// blob parts that are not valid, no wrapper, no creation time, a shred time, no
// deadline, or a deadline more than ItemKeyAttemptDeadline after the creation. It
// does not check started: the store does, with the clock of the database.
func NewPreparedItemKey(k ItemKey, started, deadline time.Time) (PreparedItemKey, error) {
	if err := checkRef(k.Ref); err != nil {
		return PreparedItemKey{}, err
	}

	if _, err := itemKeyRel(k.ID, k.Blob.Version, k.Blob.Attempt); err != nil {
		return PreparedItemKey{}, err
	}

	switch {
	case k.Blob.Size < 1 || k.Blob.Size > MaxWrappedItemKeyBytes:
		return PreparedItemKey{}, fmt.Errorf("%w: item key blob of %d bytes", ErrInvalidItemRef, k.Blob.Size)
	case k.WrapperID == "":
		return PreparedItemKey{}, fmt.Errorf("%w: item key %q has no wrapper ID", ErrInvalidItemRef, k.ID)
	case k.CreatedAt.IsZero():
		return PreparedItemKey{}, fmt.Errorf("%w: item key %q has no creation time", ErrInvalidItemRef, k.ID)
	case k.Shredded():
		return PreparedItemKey{}, fmt.Errorf("%w: item key %q is prepared shredded", ErrInvalidItemRef, k.ID)
	case deadline.After(k.CreatedAt.Add(ItemKeyAttemptDeadline)):
		return PreparedItemKey{}, fmt.Errorf("%w: the attempt of item key %q is longer than %s", ErrInvalidItemRef,
			k.ID, ItemKeyAttemptDeadline)
	case deadline.IsZero():
		return PreparedItemKey{}, fmt.Errorf("%w: item key %q has no attempt deadline", ErrInvalidItemRef, k.ID)
	}

	return PreparedItemKey{started: started, deadline: deadline, key: k, ns: "", stored: false}, nil
}

// Ref returns the reference of the item that the key is for. It is the zero
// reference for the zero value.
func (p PreparedItemKey) Ref() ItemRef { return p.key.Ref }

// Record returns the record that the store writes.
func (p PreparedItemKey) Record() ItemKey { return p.key }

// Stored reports whether the item had a committed record at the prepare. The
// store then writes no record: it reads the stored one.
func (p PreparedItemKey) Stored() bool { return p.stored }

// Deadline returns the attempt deadline: the store commits the record before
// it, or not at all. The zero value has the zero time, which is always past.
func (p PreparedItemKey) Deadline() time.Time { return p.deadline }

// Started returns the time on the clock of the database before the blob write. The
// store refuses the record unless CheckAttemptStarted accepts it. The zero value has
// the zero time, which is always refused.
func (p PreparedItemKey) Started() time.Time { return p.started }

// CheckItem returns ErrInvalidItemRef unless p is the key of the item want. A
// store calls it in the transaction that creates the item, with the reference
// that it builds from the rows of that transaction.
//
// Defense in depth: the service prepares the key for the same item. This check
// stays so that a record never lands for another item than the row that commits
// with it, whoever calls the store. It does not rely on the service.
func (p PreparedItemKey) CheckItem(want ItemRef) error {
	if err := checkRef(p.key.Ref); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidItemRef, err)
	}

	if p.key.Ref != want {
		return fmt.Errorf("%w: the prepared item key is not the key of %s", ErrInvalidItemRef, want)
	}

	return nil
}
