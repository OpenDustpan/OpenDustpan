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

// requirePerson refuses a principal that is not a person. It returns refusal,
// the sentinel of the port, wrapped with principal.ErrNotFound for no such
// principal and for a principal of another kind. SQLite has one writer, so
// the transaction of the write holds the principal row as a lock of the row
// would.
//
// It returns the refusal of the requirement second-factor-writes-refuse-
// non-person. EnrollTOTP, ReplaceRecoveryCodes and UseRecoveryCode call it
// through inPersonAuditedTx, which commits their denial entry, and
// CreatePending calls it directly.
//
// Defense in depth: the service of the later change mfa checks the kind of
// the principal too. This guard does not rely on that check, so that a new
// caller cannot store a second factor for a service or an agent.
func requirePerson(ctx context.Context, q *db.Queries, id string, refusal error) error {
	p, err := q.GetLocalUserPrincipal(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %w: %s", refusal, principal.ErrNotFound, id)
	}

	if err != nil {
		return fmt.Errorf("select principal of a second factor: %w", err)
	}

	if p.Kind != string(principal.KindPerson) {
		return fmt.Errorf("%w: %w: the principal is a %s, not a person", refusal, principal.ErrNotFound, p.Kind)
	}

	return nil
}

// inPersonAuditedTx runs fn and appends e in one transaction, after
// requirePerson accepts the principal personID. A refusal of requirePerson
// commits the entry e, as the denial record, and then returns the refusal:
// it does not return inside the transaction, which would roll the entry back.
// An error of fn rolls everything back.
func (s *Store) inPersonAuditedTx(
	ctx context.Context, personID string, refusal error, e audit.Entry, fn func(q *db.Queries) error,
) error {
	if err := validServerEntry(e); err != nil {
		return err
	}

	var refused error

	err := s.inTx(ctx, func(q *db.Queries) error {
		// Defense in depth: the service of the later change mfa checks the
		// kind of the principal too. This guard does not rely on that check.
		if err := requirePerson(ctx, q, personID, refusal); err != nil {
			refused = err

			return appendEntryIn(ctx, q, e)
		}

		if err := fn(q); err != nil {
			return err
		}

		return appendEntryIn(ctx, q, e)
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
