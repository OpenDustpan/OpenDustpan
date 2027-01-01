package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/principal"
)

// requirePerson refuses a principal that is not a person. It returns sentinel,
// the sentinel of the port, wrapped with principal.ErrNotFound for no such
// principal and for a principal of another kind. SQLite has one writer, so
// the transaction of the write holds the principal row as a lock of the row
// would.
//
// EnrollTOTP and the writes of recovery and enrollment codes call it through
// inPersonAuditedTx, which commits their denial entry, and CreatePending and
// CompletePending call it directly.
//
// Defense in depth: the service checks the kind of the principal too. This
// guard does not rely on that check, so that a new caller cannot store a
// second factor for a service or an agent.
func requirePerson(ctx context.Context, q *db.Queries, id string, sentinel error) error {
	p, err := q.GetLocalUserPrincipal(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %w: %s", sentinel, principal.ErrNotFound, id)
	}

	if err != nil {
		return fmt.Errorf("select principal of a second factor: %w", err)
	}

	if p.Kind != string(principal.KindPerson) {
		return fmt.Errorf("%w: %w: the principal is a %s, not a person", sentinel, principal.ErrNotFound, p.Kind)
	}

	return nil
}

// personEntries holds the entry of a successful write and the entry of the
// refusal of the person guard that comes before it.
type personEntries struct {
	success audit.Entry
	denial  audit.Entry
	// before holds the entries that fn adds for a change that comes with the
	// write. A success appends them before the entry success. A refusal
	// appends none of them.
	before []audit.Entry
}

// personAuditedCall holds the input and the answer of inPersonAuditedTx.
type personAuditedCall struct {
	personID string
	sentinel error
	entries  *personEntries
	fn       func(q *db.Queries) error
	refused  error
}

// inPersonAuditedTx runs fn and appends entries.success in one transaction,
// after requirePerson accepts the principal personID. A refusal of
// requirePerson commits the entry entries.denial, as the denial record, and
// then returns the refusal: it does not return inside the transaction, which
// would roll the entry back. A refusal of fn commits the same entry and
// returns the refusal of fn. A read failure of requirePerson or any other
// error rolls everything back.
func (s *Store) inPersonAuditedTx(
	ctx context.Context, personID string, sentinel error, entries *personEntries, fn func(q *db.Queries) error,
) error {
	if err := validServerEntry(entries.success); err != nil {
		return err
	}

	if err := validServerEntry(entries.denial); err != nil {
		return err
	}

	call := &personAuditedCall{personID: personID, sentinel: sentinel, entries: entries, fn: fn, refused: nil}

	err := s.inTx(ctx, func(q *db.Queries) error {
		return applyPersonAuditedTx(ctx, q, call)
	})
	if err != nil {
		return err
	}

	return call.refused
}

// applyPersonAuditedTx runs the function of call and appends the entries of
// call.entries in q.
func applyPersonAuditedTx(ctx context.Context, q *db.Queries, call *personAuditedCall) error {
	if err := requirePerson(ctx, q, call.personID, call.sentinel); err != nil {
		if !errors.Is(err, principal.ErrNotFound) {
			return err
		}

		call.refused = err

		return appendEntryIn(ctx, q, call.entries.denial)
	}

	fnErr := call.fn(q)
	if fnErr != nil {
		if r, ok := errors.AsType[refusal](fnErr); ok {
			call.refused = r.err

			return appendEntryIn(ctx, q, call.entries.denial)
		}

		return fnErr
	}

	for i := range call.entries.before {
		if err := validServerEntry(call.entries.before[i]); err != nil {
			return err
		}

		if err := appendEntryIn(ctx, q, call.entries.before[i]); err != nil {
			return err
		}
	}

	return appendEntryIn(ctx, q, call.entries.success)
}

// personRefusal runs requirePerson and marks its refusal (the principal is
// not a person that exists) as a refusal, so that inEntriesTx commits the
// denial entry. A read failure stays a plain error and rolls back.
func personRefusal(ctx context.Context, q *db.Queries, id string, sentinel error) error {
	err := requirePerson(ctx, q, id, sentinel)
	if err != nil && errors.Is(err, principal.ErrNotFound) {
		return refusal{err}
	}

	return err
}

// inEntriesTx runs fn in one transaction. It checks success (when it is not
// nil) and denial before the first write. When fn returns nil, the call
// appends success, if any. When fn returns a refusal, the call commits what fn
// wrote, which is nothing for the callers of this function, and appends
// denial, then returns the error of the refusal. Any other error rolls
// everything back.
func (s *Store) inEntriesTx(
	ctx context.Context, success *audit.Entry, denial audit.Entry, fn func(q *db.Queries) error,
) error {
	if success != nil {
		if err := validServerEntry(*success); err != nil {
			return err
		}
	}

	if err := validServerEntry(denial); err != nil {
		return err
	}

	var refused error

	err := s.inTx(ctx, func(q *db.Queries) error {
		fnErr := fn(q)
		if fnErr == nil {
			if success == nil {
				return nil
			}

			return appendEntryIn(ctx, q, *success)
		}

		if r, ok := errors.AsType[refusal](fnErr); ok {
			refused = r.err

			return appendEntryIn(ctx, q, denial)
		}

		return fnErr
	})
	if err != nil {
		return err
	}

	return refused
}

// appendEntryIn appends e in the transaction of q.
func appendEntryIn(ctx context.Context, q *db.Queries, e audit.Entry) error {
	if _, err := appendAuditEntry(ctx, q, e); err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	return nil
}
