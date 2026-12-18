// Package auditbatch shares the audit write checks of both SQL stores.
package auditbatch

import (
	"context"
	"errors"
	"fmt"
	"math"

	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/namespace"
)

var errWrite = errors.New("write audit batch")

// CheckInsert refuses a link to a step on every ordinary insert.
func CheckInsert(e audit.Entry) error {
	// Defense in depth: do not rely on the planned outcome binding check
	// or the unique index. A direct caller can supply a valid step number.
	for _, change := range e.Changes {
		if change.Key == "stepEntry" {
			return fmt.Errorf("%w: reserved stepEntry change", audit.ErrInvalidEntry)
		}
	}

	return nil
}

// Validate checks the whole batch before the store takes the scope lock.
// Return a fixed error because a validation error can name input text.
// An empty batch is an error, not a success with nothing written. A batch
// of more than audit.MaxBatchEntries entries is an error because the store
// holds the scope lock for the whole batch.
func Validate(scope namespace.Name, entries []audit.Entry) error {
	if len(entries) == 0 || len(entries) > audit.MaxBatchEntries {
		return audit.ErrInvalidEntry
	}
	for i := range entries {
		if entries[i].Namespace != scope || entries[i].Validate() != nil {
			return audit.ErrInvalidEntry
		}
	}

	return nil
}

// Write replaces each entry of the private batch with its stored value.
// The caller holds the scope lock and rolls back on any error.
func Write[T any](ctx context.Context, tx T, entries []audit.Entry,
	appendOne func(context.Context, T, audit.Entry) (audit.Entry, error),
) error {
	for i := range entries {
		stored, err := appendOne(ctx, tx, entries[i])
		if err != nil {
			return err
		}
		// Defense in depth: a restored tail can exhaust the sequence.
		// List uses MaxInt64 as its exclusive upper bound. Do not rely
		// on the primary key to catch an unreadable or wrapped number.
		if stored.Sequence < 1 || stored.Sequence == math.MaxInt64 {
			return errWrite
		}
		entries[i] = stored
	}

	return nil
}

// Result returns entries only after commit. Keep the domain errors and
// discard driver text, which can include data from an entry.
func Result(stored []audit.Entry, err error) ([]audit.Entry, error) {
	if err == nil {
		return stored, nil
	}

	for _, cause := range []error{
		audit.ErrInvalidEntry, audit.ErrInvalidOrigin, audit.ErrChainStateMissing,
		namespace.ErrFenced, namespace.ErrNotFound, namespace.ErrUnavailable,
		context.Canceled, context.DeadlineExceeded,
	} {
		if errors.Is(err, cause) {
			return nil, cause
		}
	}

	return nil, errWrite
}
