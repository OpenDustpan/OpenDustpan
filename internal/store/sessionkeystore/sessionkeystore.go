// Package sessionkeystore holds the writes of session.KeyStore that both SQL
// adapters share. Each adapter runs them in its own transaction, with the
// lock that orders the writes of the scope @server, so that each add and
// each retire checks its input, writes, sets the end of the seal of each
// version, and appends its audit entry in that transaction.
package sessionkeystore

import (
	"context"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

// Tx is the part of one transaction of an adapter that the writes need.
type Tx interface {
	// Insert stores k and reports false when its ID is taken.
	Insert(ctx context.Context, k session.WrappedKey) (bool, error)
	// List returns each version that is not retired, newest first.
	List(ctx context.Context) ([]session.WrappedKey, error)
	// RetiredAt reads the retirement time of the version id: zero while it is
	// not retired. It reports false when the version does not exist.
	RetiredAt(ctx context.Context, id string) (time.Time, bool, error)
	// Retire sets the retirement time of the version id, and returns the
	// count of rows that it wrote.
	Retire(ctx context.Context, id string, at time.Time) (int64, error)
	// SetSealsUntil sets the end of the seal of the version id. The zero time
	// is no end.
	SetSealsUntil(ctx context.Context, id string, until time.Time) error
	// Append appends e to the audit log of the installation.
	Append(ctx context.Context, e audit.Entry) error
}

// ValidEntry returns audit.ErrInvalidEntry when e fails validation or names
// a scope other than audit.ServerScope.
func ValidEntry(e audit.Entry) error {
	if err := e.Validate(); err != nil {
		return fmt.Errorf("%w: %w", audit.ErrInvalidEntry, err)
	}

	if e.Namespace != audit.ServerScope {
		return fmt.Errorf("%w: a session key entry is in the scope %s", audit.ErrInvalidEntry, audit.ServerScope)
	}

	return nil
}

// checkAdd checks the input of an add.
//
// Defense in depth: each adapter checks k and e before it opens the
// transaction. These checks stay, so that a new caller of the shared write
// cannot skip them, and they do not rely on the adapter.
func checkAdd(k session.WrappedKey, e audit.Entry) error {
	if err := k.Validate(); err != nil {
		return err
	}

	return ValidEntry(e)
}

// Add stores k, sets the end of the seal of each version, and appends e, in
// the transaction of tx. It returns session.ErrInvalid for a k that
// WrappedKey.Validate refuses, session.ErrAlreadyExists for a taken ID, and
// audit.ErrInvalidEntry for an entry that fails validation.
func Add(ctx context.Context, tx Tx, k session.WrappedKey, e audit.Entry) error {
	if err := checkAdd(k, e); err != nil {
		return err
	}

	ok, err := tx.Insert(ctx, k)
	if err != nil {
		return fmt.Errorf("insert the session key: %w", err)
	}

	if !ok {
		return fmt.Errorf("%w: session key %s", session.ErrAlreadyExists, k.ID)
	}

	if err := setSealsUntil(ctx, tx); err != nil {
		return err
	}

	if err := tx.Append(ctx, e); err != nil {
		return fmt.Errorf("append the session key entry: %w", err)
	}

	return nil
}

// AddFirst is Add for a store that lists no version. It reports true when it
// stored k, and false, with no change and no entry, when the store lists a
// version.
//
// The caller holds the lock that orders the writes of the scope @server from
// before the list to the end of the transaction. Without that lock, two
// transactions can both list no version, and both then insert one.
func AddFirst(ctx context.Context, tx Tx, k session.WrappedKey, e audit.Entry) (bool, error) {
	// A bad input is an error also when the store lists a version.
	if err := checkAdd(k, e); err != nil {
		return false, err
	}

	open, err := tx.List(ctx)
	if err != nil {
		return false, fmt.Errorf("list the session keys: %w", err)
	}

	if len(open) > 0 {
		return false, nil
	}

	if err := Add(ctx, tx, k, e); err != nil {
		return false, err
	}

	return true, nil
}

// Retire sets the retirement time of each version of ids to at, sets the end
// of the seal of each version, and appends e, in the transaction of tx. It
// returns session.ErrInvalid for no ID, an ID outside session.ValidKeyID, a
// zero time or the newest version, session.ErrKeyNotFound for a version that
// does not exist, session.ErrKeyRetired for a retired one, and
// audit.ErrInvalidEntry for an entry that fails validation. The caller rolls
// the transaction back on an error, so nothing changes.
func Retire(ctx context.Context, tx Tx, ids []string, at time.Time, e audit.Entry) error {
	if len(ids) == 0 || at.IsZero() {
		return fmt.Errorf("%w: a retire needs key IDs and a time", session.ErrInvalid)
	}

	for _, id := range ids {
		if err := session.ValidKeyID(id); err != nil {
			return err
		}
	}

	if err := ValidEntry(e); err != nil {
		return err
	}

	open, err := tx.List(ctx)
	if err != nil {
		return fmt.Errorf("list the session keys: %w", err)
	}

	for _, id := range ids {
		if err := retireOne(ctx, tx, open, id, at); err != nil {
			return err
		}
	}

	if err := setSealsUntil(ctx, tx); err != nil {
		return err
	}

	if err := tx.Append(ctx, e); err != nil {
		return fmt.Errorf("append the session key entry: %w", err)
	}

	return nil
}

// retireOne retires the version id. open holds the versions that were not
// retired at the start of the transaction, newest first.
func retireOne(ctx context.Context, tx Tx, open []session.WrappedKey, id string, at time.Time) error {
	if len(open) > 0 && open[0].ID == id {
		return fmt.Errorf("%w: the newest session key cannot retire", session.ErrInvalid)
	}

	retired, found, err := tx.RetiredAt(ctx, id)
	if err != nil {
		return fmt.Errorf("read the session key %s: %w", id, err)
	}

	switch {
	case !found:
		return fmt.Errorf("%w: %s", session.ErrKeyNotFound, id)
	case !retired.IsZero():
		return fmt.Errorf("%w: %s", session.ErrKeyRetired, id)
	}

	n, err := tx.Retire(ctx, id, at)
	if err != nil {
		return fmt.Errorf("retire the session key %s: %w", id, err)
	}

	if n != 1 {
		// The read above found it open in this transaction, so the write of
		// a second ID that repeats the first one lands here.
		return fmt.Errorf("%w: %s", session.ErrKeyRetired, id)
	}

	return nil
}

// setSealsUntil sets the end of the seal of each version that is not
// retired: the earliest SealsFrom of a newer version, and no end for the
// newest.
func setSealsUntil(ctx context.Context, tx Tx) error {
	open, err := tx.List(ctx)
	if err != nil {
		return fmt.Errorf("list the session keys: %w", err)
	}

	until := ends(open)

	for i := range open {
		if open[i].SealsUntil.Equal(until[i]) {
			continue
		}

		if err := tx.SetSealsUntil(ctx, open[i].ID, until[i]); err != nil {
			return fmt.Errorf("set the end of the seal of the session key %s: %w", open[i].ID, err)
		}
	}

	return nil
}

// ends returns the end of the seal of each version of open, newest first.
func ends(open []session.WrappedKey) []time.Time {
	out := make([]time.Time, len(open))

	var earliest time.Time

	for i := range open {
		if i > 0 {
			out[i] = earliest
		}

		if i == 0 || open[i].SealsFrom.Before(earliest) {
			earliest = open[i].SealsFrom
		}
	}

	return slices.Clip(out)
}
