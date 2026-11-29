package sqlite

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/internal/ident"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
)

var _ mfa.RecoveryCodeStore = (*Store)(nil)

// ReplaceRecoveryCodes implements mfa.RecoveryCodeStore. The store keeps the
// digest of each code, as 64 lowercase hex digits, and never a code.
func (s *Store) ReplaceRecoveryCodes(
	ctx context.Context, personID string, ds []mfa.Digest, e audit.Entry,
) error {
	if err := checkRecoveryCodeSet(personID, ds); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var refused error

	err := s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		// A refusal wrote nothing. The transaction commits, so that e is the
		// audit record of the denial.
		if err := requirePerson(ctx, q, personID, mfa.ErrInvalid); err != nil {
			if errors.Is(err, mfa.ErrInvalid) {
				refused = err

				return nil
			}

			return err
		}

		if _, err := q.DeleteRecoveryCodesOfPerson(ctx, personID); err != nil {
			return fmt.Errorf("delete the earlier codes: %w", err)
		}

		for _, d := range ds {
			code := db.InsertRecoveryCodeParams{PersonID: personID, Digest: d.String()}

			if err := q.InsertRecoveryCode(ctx, code); err != nil {
				return fmt.Errorf("insert a code: %w", err)
			}
		}

		return nil
	})
	if err != nil {
		return err
	}

	return refused
}

// checkRecoveryCodeSet returns mfa.ErrInvalid unless ds holds
// mfa.RecoveryCodeCount distinct digests, and personID is an identifier.
//
// Defense in depth: the primary key of mfa_recovery_codes refuses a repeated
// digest too, and the service makes the set. This check stays so that a new
// caller cannot store a short set, and it does not rely on the schema.
func checkRecoveryCodeSet(personID string, ds []mfa.Digest) error {
	if !ident.Valid(personID, mfa.MaxIDLength) {
		return fmt.Errorf("%w: person ID", mfa.ErrInvalid)
	}

	if len(ds) != mfa.RecoveryCodeCount {
		return fmt.Errorf("%w: %d recovery code digests, want %d", mfa.ErrInvalid, len(ds), mfa.RecoveryCodeCount)
	}

	seen := make(map[mfa.Digest]bool, len(ds))

	for _, d := range ds {
		if seen[d] {
			return fmt.Errorf("%w: a recovery code digest repeats", mfa.ErrInvalid)
		}

		seen[d] = true
	}

	return nil
}

// UseRecoveryCode implements mfa.RecoveryCodeStore. The delete of the row is
// the use: of two calls at the same time, one deletes the row.
func (s *Store) UseRecoveryCode(ctx context.Context, personID string, d mfa.Digest, e audit.Entry) (int, error) {
	// Defense in depth: the service validates it too; this check stays so that a new caller cannot skip it.
	if !ident.Valid(personID, mfa.MaxIDLength) {
		return 0, fmt.Errorf("%w: person ID", mfa.ErrInvalid)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	left := 0

	var refused error

	err := s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		// A refusal wrote nothing. The transaction commits, so that e is the
		// audit record of the denial.
		if err := requirePerson(ctx, q, personID, mfa.ErrInvalid); err != nil {
			if errors.Is(err, mfa.ErrInvalid) {
				refused = err

				return nil
			}

			return err
		}

		n, err := q.DeleteRecoveryCode(ctx, db.DeleteRecoveryCodeParams{PersonID: personID, Digest: d.String()})
		if err != nil {
			return fmt.Errorf("delete the code: %w", err)
		}

		if n == 0 {
			return mfa.ErrNotFound
		}

		count, err := q.CountRecoveryCodes(ctx, personID)
		if err != nil {
			return fmt.Errorf("count the codes: %w", err)
		}

		left = int(count)

		return nil
	})
	if err != nil {
		return 0, err
	}

	if refused != nil {
		return 0, refused
	}

	return left, nil
}

// RecoveryCodesLeft implements mfa.RecoveryCodeStore.
func (s *Store) RecoveryCodesLeft(ctx context.Context, personID string) (int, error) {
	// Defense in depth: the service validates it too; this check stays so
	// that a new caller cannot skip it, and it does not rely on the service.
	if !ident.Valid(personID, mfa.MaxIDLength) {
		return 0, fmt.Errorf("%w: person ID", mfa.ErrInvalid)
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	n, err := s.queries.CountRecoveryCodes(ctx, personID)
	if err != nil {
		return 0, fmt.Errorf("count the codes: %w", err)
	}

	return int(n), nil
}
