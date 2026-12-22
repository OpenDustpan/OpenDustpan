package sqlite

import (
	"context"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/schema"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/installation"
)

var _ installation.AgreementStore = (*Store)(nil)

// RecordSigningKey implements installation.AgreementStore. The write lock
// of SQLite orders two starts at the same time.
func (s *Store) RecordSigningKey(
	ctx context.Context, use installation.SigningKeyUse, e audit.Entry,
) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Defense in depth: the server validates the keys too; this check stays so
	// that a new caller cannot record a value that is no public key.
	if err := use.Validate(); err != nil {
		return false, fmt.Errorf("record signing key: %w", err)
	}

	added := false

	err := s.inAgreementTx(ctx, &e, func(q *db.Queries) (bool, error) {
		recorded, err := listSigningKeys(ctx, q)
		if err != nil {
			return false, err
		}

		add, err := use.Check(recorded)
		if err != nil || !add {
			return false, err
		}

		row, err := use.Row(e.At)
		if err != nil {
			return false, err
		}

		e.Changes = append(e.Changes, row.Change())
		added = true

		return true, q.InsertAuditSigningKey(ctx, db.InsertAuditSigningKeyParams{
			KeyID:        row.ID,
			PublicKey:    row.PublicKey,
			RecordedAtMs: codec.Millis(row.RecordedAt),
			RecordedBy:   row.RecordedBy,
		})
	})
	if err != nil {
		return false, agreementError("record signing key", err)
	}

	return added, nil
}

// ListSigningKeys implements installation.AgreementStore.
func (s *Store) ListSigningKeys(ctx context.Context) ([]installation.SigningKey, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := listSigningKeys(ctx, s.queries)
	if err != nil {
		return nil, agreementError("select signing keys", err)
	}

	return rows, nil
}

func listSigningKeys(ctx context.Context, q *db.Queries) ([]installation.SigningKey, error) {
	rows, err := q.ListAuditSigningKeys(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]installation.SigningKey, 0, len(rows))
	for _, row := range rows {
		out = append(out, installation.SigningKey{
			RecordedAt: time.UnixMilli(row.RecordedAtMs).UTC(), ID: row.KeyID,
			PublicKey: row.PublicKey, RecordedBy: row.RecordedBy,
		})
	}

	return out, nil
}

// DeleteSigningKey implements installation.AgreementStore.
func (s *Store) DeleteSigningKey(ctx context.Context, id string, e audit.Entry) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Defense in depth: the handler validates the ID too.
	if err := installation.ValidKeyID(id); err != nil {
		return fmt.Errorf("delete signing key: %w", err)
	}

	return s.deleteAgreementRow(
		ctx,
		"delete signing key",
		e,
		installation.ErrSigningKeyNotFound,
		func(q *db.Queries) (int64, error) {
			return q.DeleteAuditSigningKey(ctx, id)
		},
	)
}

// KeepTokenHashing implements installation.AgreementStore. The insert does
// nothing when a row exists, so of two starts at the same time both read the
// salt of the first one.
func (s *Store) KeepTokenHashing(
	ctx context.Context, candidate installation.TokenHashing,
) (installation.TokenHashing, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	none := installation.TokenHashing{Salt: nil, MemoryKiB: 0, Iterations: 0, Parallelism: 0}

	// Defense in depth: the server validates the candidate too.
	if err := candidate.Validate(); err != nil {
		return none, fmt.Errorf("keep token hashing: %w", err)
	}

	kept := none

	err := s.inMinimumTx(ctx, func(q *db.Queries) error {
		err := q.InsertBootstrapTokenHashing(ctx, db.InsertBootstrapTokenHashingParams{
			Salt: candidate.Salt, MemoryKib: int64(candidate.MemoryKiB),
			Iterations: int64(candidate.Iterations), Parallelism: int64(candidate.Parallelism),
		})
		if err != nil {
			return err
		}

		row, err := q.GetBootstrapTokenHashing(ctx)
		if err != nil {
			return err
		}

		kept, err = installation.StoredTokenHashing(row.Salt, row.MemoryKib, row.Iterations, row.Parallelism)

		return err
	})
	if err != nil {
		return none, agreementError("keep token hashing", err)
	}

	return kept, nil
}

// RecordBootstrapTokens implements installation.AgreementStore. The write lock
// of SQLite orders two starts at the same time.
func (s *Store) RecordBootstrapTokens(
	ctx context.Context, use installation.TokenUse, e audit.Entry,
) (installation.TokenPlan, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	none := installation.TokenPlan{Add: nil, Drop: nil}

	// Defense in depth: the server validates the list too.
	if err := use.Validate(); err != nil {
		return none, fmt.Errorf("record bootstrap tokens: %w", err)
	}

	plan := none

	err := s.inAgreementTx(ctx, &e, func(q *db.Queries) (bool, error) {
		recorded, err := listRecordedTokens(ctx, q)
		if err != nil {
			return false, err
		}

		plan, err = use.Plan(recorded, e.At)
		if err != nil || plan.Empty() {
			return false, err
		}

		e.Changes = append(e.Changes, plan.Changes()...)

		return true, writeTokenPlan(ctx, q, plan)
	})
	if err != nil {
		return none, agreementError("record bootstrap tokens", err)
	}

	return plan, nil
}

func writeTokenPlan(ctx context.Context, q *db.Queries, plan installation.TokenPlan) error {
	for _, row := range plan.Drop {
		if _, err := q.DeleteBootstrapToken(ctx, row.ID); err != nil {
			return err
		}
	}

	for _, row := range plan.Add {
		err := q.InsertBootstrapToken(ctx, db.InsertBootstrapTokenParams{
			ID: row.ID, Position: int64(row.Position), Verifier: row.Verifier,
			RecordedAtMs: codec.Millis(row.RecordedAt), RecordedBy: row.RecordedBy,
		})
		if err != nil {
			return err
		}
	}

	return nil
}

func listRecordedTokens(ctx context.Context, q *db.Queries) ([]installation.StoredToken, error) {
	rows, err := q.ListBootstrapTokens(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]installation.StoredToken, 0, len(rows))
	for _, row := range rows {
		out = append(out, installation.StoredToken{
			RecordedAt: time.UnixMilli(row.RecordedAtMs).UTC(), ID: row.ID, RecordedBy: row.RecordedBy,
			Position: int(row.Position), Verifier: row.Verifier,
		})
	}

	return out, nil
}

// ListBootstrapTokens implements installation.AgreementStore.
func (s *Store) ListBootstrapTokens(ctx context.Context) ([]installation.RecordedToken, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	rows, err := listRecordedTokens(ctx, s.queries)
	if err != nil {
		return nil, agreementError("select bootstrap tokens", err)
	}

	out := make([]installation.RecordedToken, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.RecordedToken)
	}

	return out, nil
}

// DeleteBootstrapToken implements installation.AgreementStore.
func (s *Store) DeleteBootstrapToken(ctx context.Context, id string, e audit.Entry) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// Defense in depth: the handler validates the ID too.
	if err := installation.ValidRecordID(id); err != nil {
		return fmt.Errorf("delete bootstrap token: %w", err)
	}

	return s.deleteAgreementRow(
		ctx,
		"delete bootstrap token",
		e,
		installation.ErrTokenRecordNotFound,
		func(q *db.Queries) (int64, error) {
			return q.DeleteBootstrapToken(ctx, id)
		},
	)
}

// deleteAgreementRow runs del, which deletes one row, with the entry e in one
// transaction. It returns missing when del finds no row.
func (s *Store) deleteAgreementRow(
	ctx context.Context, op string, e audit.Entry, missing error, del func(q *db.Queries) (int64, error),
) error {
	err := s.inAgreementTx(ctx, &e, func(q *db.Queries) (bool, error) {
		deleted, err := del(q)
		if err == nil && deleted == 0 {
			err = missing
		}

		return true, err
	})
	if err != nil {
		return agreementError(op, err)
	}

	return nil
}

// inAgreementTx runs fn in one control transaction with the write lock of SQLite and
// appends e when fn reports a change, so the comparison, the rows and the entry
// commit together. It works in maintenance mode, because a start and its repair
// must work there too.
func (s *Store) inAgreementTx(
	ctx context.Context, e *audit.Entry, fn func(q *db.Queries) (bool, error),
) error {
	return s.inMinimumTx(ctx, func(q *db.Queries) error {
		changed, err := fn(q)
		if err != nil || !changed {
			return err
		}

		if entryErr := validServerEntry(*e); entryErr != nil {
			return entryErr
		}

		_, err = appendAuditEntry(ctx, q, *e)

		return err
	})
}

// agreementError keeps the errors that the port names and turns each other
// one into ErrUnavailable, so that no driver error reaches a caller.
func agreementError(op string, err error) error {
	for _, known := range []error{
		installation.ErrSigningKeyUnknown, installation.ErrSigningKeyNotFound, installation.ErrTokenMoved,
		installation.ErrTokenRecordNotFound, installation.ErrInvalidAgreement, audit.ErrInvalidEntry,
		schema.ErrBinaryBelowMinimum,
	} {
		if errors.Is(err, known) {
			return fmt.Errorf("%s: %w", op, err)
		}
	}

	return fmt.Errorf("%s sqlite database: %w", op, storeerr.Sentinel(installation.ErrUnavailable, err))
}
