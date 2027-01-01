package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
)

var _ mfa.EnrollmentCodeStore = (*Store)(nil)

// IssueEnrollmentCode implements mfa.EnrollmentCodeStore.
func (s *Store) IssueEnrollmentCode(
	ctx context.Context, c mfa.EnrollmentCode, d mfa.Digest, ended func(old mfa.EnrollmentCode) audit.Entry,
	pair *mfa.EnrollmentEntries,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	entries := &personEntries{success: pair.Success, denial: pair.Denial, before: nil}

	return s.inPersonAuditedTx(ctx, c.PersonID, mfa.ErrInvalid, entries, func(q *db.Queries) error {
		// Defense in depth: the service makes the code and checks the reason.
		// This check does not rely on it, so that a new caller cannot store a
		// code that lives too long or a code for its own account. It runs
		// before the first write, so its refusal commits the denial entry and
		// nothing else.
		if err := c.Validate(); err != nil {
			return refusal{err}
		}

		if err := requireEnrollable(ctx, q, c.PersonID); err != nil {
			return err
		}

		if err := endEnrollmentCode(ctx, q, c.PersonID, entries, ended); err != nil {
			return err
		}

		n, err := q.CreateMFAEnrollmentCode(ctx, db.CreateMFAEnrollmentCodeParams{
			ID:          c.ID,
			PersonID:    c.PersonID,
			Digest:      d.String(),
			CreatedBy:   c.CreatedBy,
			Reason:      c.Reason,
			CreatedAtMs: codec.Millis(c.CreatedAt),
			ExpiresAtMs: codec.Millis(c.ExpiresAt),
		})
		if err != nil {
			return fmt.Errorf("insert enrollment code: %w", err)
		}

		// It is a plain error on purpose: the delete of the earlier code is
		// already written, and a refusal would commit it.
		if n != 1 {
			return fmt.Errorf("%w: enrollment code", mfa.ErrAlreadyExists)
		}

		return nil
	})
}

// requireEnrollable refuses a person who is disabled, a break-glass account and
// the demo person, whose password is public. The caller runs after requirePerson, before its first write.
//
// Defense in depth: the service reads the person too, and a disabled person has
// no session. This check does not rely on them.
func requireEnrollable(ctx context.Context, q *db.Queries, personID string) error {
	account, err := q.GetLocalUserPrincipal(ctx, personID)
	if err != nil {
		return fmt.Errorf("select the person of an enrollment code: %w", err)
	}

	state, err := q.GetSessionPrincipal(ctx, personID)
	if err != nil {
		return fmt.Errorf("select the state of the person of an enrollment code: %w", err)
	}

	if account.BreakGlass || account.Subject == principal.DemoSubject || state.DisabledAtMs.Valid {
		return refusal{fmt.Errorf("%w: a disabled person, a break-glass account or the demo person enrolls no factor",
			mfa.ErrInvalid)}
	}

	return nil
}

// endEnrollmentCode deletes the code of the person personID, if any, and adds
// the entry of its end to entries.
func endEnrollmentCode(
	ctx context.Context, q *db.Queries, personID string, entries *personEntries,
	ended func(old mfa.EnrollmentCode) audit.Entry,
) error {
	row, err := q.GetMFAEnrollmentCode(ctx, personID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("select earlier enrollment code: %w", err)
	}

	old := enrollmentCodeOf(row)

	_, err = q.DeleteMFAEnrollmentCode(ctx, db.DeleteMFAEnrollmentCodeParams{PersonID: personID, ID: old.ID})
	if err != nil {
		return fmt.Errorf("delete earlier enrollment code: %w", err)
	}

	entries.before = append(entries.before, ended(old))

	return nil
}

// EnrollmentCodeOf implements mfa.EnrollmentCodeStore.
func (s *Store) EnrollmentCodeOf(ctx context.Context, personID string) (mfa.EnrollmentCode, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	row, err := s.queries.GetMFAEnrollmentCode(ctx, personID)
	if errors.Is(err, sql.ErrNoRows) {
		return mfa.EnrollmentCode{}, fmt.Errorf("%w: enrollment code", mfa.ErrNotFound)
	}

	if err != nil {
		return mfa.EnrollmentCode{}, fmt.Errorf("select enrollment code: %w", err)
	}

	return enrollmentCodeOf(row), nil
}

// UseEnrollmentCode implements mfa.EnrollmentCodeStore. One delete with the
// digest and the time decides, so of two uses at the same time one wins.
func (s *Store) UseEnrollmentCode(
	ctx context.Context, personID string, d mfa.Digest, at time.Time, pair *mfa.EnrollmentEntries,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	entries := &personEntries{success: pair.Success, denial: pair.Denial, before: nil}

	return s.inPersonAuditedTx(ctx, personID, mfa.ErrInvalid, entries, func(q *db.Queries) error {
		if err := requireEnrollable(ctx, q, personID); err != nil {
			return err
		}

		n, err := q.UseMFAEnrollmentCode(ctx, db.UseMFAEnrollmentCodeParams{
			PersonID: personID, Digest: d.String(), AtMs: codec.Millis(at),
		})
		if err != nil {
			return fmt.Errorf("use enrollment code: %w", err)
		}

		if n != 1 {
			return refusal{fmt.Errorf("%w: enrollment code", mfa.ErrNotFound)}
		}

		return nil
	})
}

// RevokeEnrollmentCode implements mfa.EnrollmentCodeStore.
func (s *Store) RevokeEnrollmentCode(ctx context.Context, personID, id string, pair *mfa.EnrollmentEntries) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	entries := &personEntries{success: pair.Success, denial: pair.Denial, before: nil}

	return s.inPersonAuditedTx(ctx, personID, mfa.ErrInvalid, entries, func(q *db.Queries) error {
		n, err := q.DeleteMFAEnrollmentCode(ctx, db.DeleteMFAEnrollmentCodeParams{PersonID: personID, ID: id})
		if err != nil {
			return fmt.Errorf("delete enrollment code: %w", err)
		}

		if n != 1 {
			return refusal{fmt.Errorf("%w: enrollment code", mfa.ErrNotFound)}
		}

		return nil
	})
}

// PruneEnrollmentCodes implements mfa.EnrollmentCodeStore.
func (s *Store) PruneEnrollmentCodes(
	ctx context.Context, at time.Time, ended func(old mfa.EnrollmentCode) audit.Entry,
) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var n int64

	err := s.inTx(ctx, func(q *db.Queries) error {
		rows, err := q.ListExpiredMFAEnrollmentCodes(ctx, db.ListExpiredMFAEnrollmentCodesParams{
			AtMs: codec.Millis(at), Batch: mfa.EnrollmentPruneBatch,
		})
		if err != nil {
			return fmt.Errorf("select expired enrollment codes: %w", err)
		}

		for _, row := range rows {
			old := enrollmentCodeOf(db.GetMFAEnrollmentCodeRow(row))
			ref := db.DeleteMFAEnrollmentCodeParams{PersonID: old.PersonID, ID: old.ID}

			deleted, err := q.DeleteMFAEnrollmentCode(ctx, ref)
			if err != nil {
				return fmt.Errorf("delete expired enrollment code: %w", err)
			}

			e := ended(old)
			if err := validServerEntry(e); err != nil {
				return err
			}

			if err := appendEntryIn(ctx, q, e); err != nil {
				return err
			}

			n += deleted
		}

		return nil
	})
	if err != nil {
		return 0, err
	}

	return n, nil
}

func enrollmentCodeOf(row db.GetMFAEnrollmentCodeRow) mfa.EnrollmentCode {
	return mfa.EnrollmentCode{
		CreatedAt: codec.FromMillis(row.CreatedAtMs),
		ExpiresAt: codec.FromMillis(row.ExpiresAtMs),
		ID:        row.ID,
		PersonID:  row.PersonID,
		CreatedBy: row.CreatedBy,
		Reason:    row.Reason,
	}
}
