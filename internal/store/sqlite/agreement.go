package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/schema"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/installation"
)

var _ installation.AgreementStore = (*Store)(nil)

// RecordStart implements installation.AgreementStore. The write lock
// of SQLite orders two starts at the same time.
func (s *Store) RecordStart(
	ctx context.Context, use installation.StartUse, entries *installation.StartEntries,
) (installation.StartPlan, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	none := installation.StartPlan{
		SigningKey: nil, Hashing: nil, Tokens: installation.TokenPlan{Add: nil, Drop: nil, Older: nil},
	}

	// Defense in depth: the server validates the keys and the list too; this
	// check stays so that a new caller cannot record a value that is not
	// allowed.
	if err := use.Validate(); err != nil {
		return none, fmt.Errorf("record start: %w", err)
	}

	plan := none

	err := s.inAgreementTx(ctx, func(q *db.Queries) ([]audit.Entry, error) {
		record, err := readStartRecord(ctx, q, use)
		if err != nil {
			return nil, err
		}

		// The plan is complete before the first write, so a refused start
		// changes nothing.
		plan, err = use.Plan(record)
		if err != nil {
			return nil, err
		}

		return plan.Entries(entries), writeStartPlan(ctx, q, plan)
	})
	if err != nil {
		return none, agreementError("record start", err)
	}

	return plan, nil
}

// CompareStart implements installation.AgreementStore. One snapshot serves each
// read, so the salt and the tokens agree with each other.
func (s *Store) CompareStart(ctx context.Context, use installation.StartUse) (installation.StartPlan, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	none := installation.StartPlan{
		SigningKey: nil, Hashing: nil, Tokens: installation.TokenPlan{Add: nil, Drop: nil, Older: nil},
	}

	// Defense in depth: the server validates the keys and the list too; this
	// check stays so that a new caller cannot compare a value that is not
	// allowed.
	if err := use.Validate(); err != nil {
		return none, fmt.Errorf("compare start: %w", err)
	}

	plan := none

	err := s.inReadTx(ctx, func(q *db.Queries) error {
		record, err := readStartRecord(ctx, q, use)
		if err != nil {
			return err
		}

		plan, err = use.Plan(record)

		return err
	})
	if err != nil {
		return none, agreementError("compare start", err)
	}

	return plan, nil
}

// readStartRecord reads the part of the record that use compares, in the
// transaction of q.
func readStartRecord(
	ctx context.Context, q *db.Queries, use installation.StartUse,
) (installation.StartRecord, error) {
	record := installation.StartRecord{Hashing: nil, SigningKeys: nil, Tokens: nil}

	if use.SigningKey != nil {
		keys, err := listSigningKeys(ctx, q)
		if err != nil {
			return record, err
		}

		record.SigningKeys = keys
	}

	if use.Tokens == nil {
		return record, nil
	}

	tokens, err := listRecordedTokens(ctx, q)
	if err != nil {
		return record, err
	}

	record.Tokens = tokens

	hashing, err := readTokenHashing(ctx, q)
	if errors.Is(err, installation.ErrNoTokenHashing) {
		return record, nil
	}

	if err != nil {
		return record, err
	}

	record.Hashing = &hashing

	return record, nil
}

func writeStartPlan(ctx context.Context, q *db.Queries, plan installation.StartPlan) error {
	if row := plan.SigningKey; row != nil {
		err := q.InsertAuditSigningKey(ctx, db.InsertAuditSigningKeyParams{
			KeyID:        row.ID,
			PublicKey:    row.PublicKey,
			RecordedAtMs: codec.Millis(row.RecordedAt),
			RecordedBy:   row.RecordedBy,
		})
		if err != nil {
			return err
		}
	}

	if hashing := plan.Hashing; hashing != nil {
		err := q.InsertBootstrapTokenHashing(ctx, db.InsertBootstrapTokenHashingParams{
			Salt: hashing.Salt, MemoryKib: int64(hashing.MemoryKiB),
			Iterations: int64(hashing.Iterations), Parallelism: int64(hashing.Parallelism),
		})
		if err != nil {
			return err
		}
	}

	return writeTokenPlan(ctx, q, plan.Tokens)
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

// GetTokenHashing implements installation.AgreementStore.
func (s *Store) GetTokenHashing(ctx context.Context) (installation.TokenHashing, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	hashing, err := readTokenHashing(ctx, s.queries)
	if err != nil {
		return installation.TokenHashing{Salt: nil, MemoryKiB: 0, Iterations: 0, Parallelism: 0},
			agreementError("select token hashing", err)
	}

	return hashing, nil
}

func readTokenHashing(ctx context.Context, q *db.Queries) (installation.TokenHashing, error) {
	none := installation.TokenHashing{Salt: nil, MemoryKiB: 0, Iterations: 0, Parallelism: 0}

	row, err := q.GetBootstrapTokenHashing(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return none, installation.ErrNoTokenHashing
	}

	if err != nil {
		return none, err
	}

	return installation.StoredTokenHashing(row.Salt, row.MemoryKib, row.Iterations, row.Parallelism)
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
// transaction. It returns missing when del finds no row. The answer of a keyed
// request is stored in the same transaction.
func (s *Store) deleteAgreementRow(
	ctx context.Context, op string, e audit.Entry, missing error, del func(q *db.Queries) (int64, error),
) error {
	err := s.inAgreementTx(ctx, func(q *db.Queries) ([]audit.Entry, error) {
		deleted, err := del(q)
		if err == nil && deleted == 0 {
			err = missing
		}

		if err == nil {
			err = finishCompletion(ctx, q, nil)
		}

		return []audit.Entry{e}, err
	})
	if err != nil {
		return agreementError(op, err)
	}

	return nil
}

// inAgreementTx runs fn in one control transaction with the write lock of
// SQLite and appends the entries that fn returns, so the comparison, the rows
// and the entries commit together. It works in maintenance mode, because a
// start and its repair must work there too.
func (s *Store) inAgreementTx(
	ctx context.Context, fn func(q *db.Queries) ([]audit.Entry, error),
) error {
	return s.inMinimumTx(ctx, func(q *db.Queries) error {
		entries, err := fn(q)
		if err != nil {
			return err
		}

		for i := range entries {
			if err := validServerEntry(entries[i]); err != nil {
				return err
			}

			if _, err := appendAuditEntry(ctx, q, entries[i]); err != nil {
				return err
			}
		}

		return nil
	})
}

// agreementError keeps the errors that the port names and turns each other
// one into ErrUnavailable, so that no driver error reaches a caller.
func agreementError(op string, err error) error {
	for _, known := range []error{
		installation.ErrSigningKeyUnknown, installation.ErrSigningKeyNotFound, installation.ErrTokenMoved,
		installation.ErrTokenRecordNotFound, installation.ErrNoTokenHashing, installation.ErrTokenHashingStale,
		installation.ErrTokenHashingLost, installation.ErrInvalidAgreement, audit.ErrInvalidEntry,
		idempotency.ErrLost,
		schema.ErrBinaryBelowMinimum,
	} {
		if errors.Is(err, known) {
			return fmt.Errorf("%s: %w", op, err)
		}
	}

	return fmt.Errorf("%s sqlite database: %w", op, storeerr.Sentinel(installation.ErrUnavailable, err))
}
