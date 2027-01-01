package sqlite

import (
	"context"
	"fmt"

	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
)

var _ mfa.RecoveryCodeStore = (*Store)(nil)

// ReplaceRecoveryCodes implements mfa.RecoveryCodeStore.
func (s *Store) ReplaceRecoveryCodes(
	ctx context.Context, personID string, ds []mfa.Digest, e, denial audit.Entry,
) error {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inPersonAuditedTx(
		ctx,
		personID,
		mfa.ErrInvalid,
		&personEntries{success: e, denial: denial, before: nil},
		func(q *db.Queries) error {
			// Defense in depth: the service makes the codes. This check does
			// not rely on it, so that a new caller cannot store a short or a
			// repeated set. It runs before the first write, so its refusal
			// commits the denial entry and nothing else.
			if err := checkRecoveryDigests(ds); err != nil {
				return refusal{err}
			}

			if err := q.DeleteMFARecoveryCodes(ctx, personID); err != nil {
				return fmt.Errorf("delete recovery codes: %w", err)
			}

			for _, d := range ds {
				n, err := q.CreateMFARecoveryCode(ctx, db.CreateMFARecoveryCodeParams{
					PersonID: personID, Digest: d.String(),
				})
				if err != nil {
					return fmt.Errorf("insert recovery code: %w", err)
				}

				// checkRecoveryDigests refused a repeated digest, so this case
				// does not happen. It is a plain error on purpose: the
				// delete above is already written, and a refusal would
				// commit it.
				if n != 1 {
					return fmt.Errorf("%w: a recovery code is not unique", mfa.ErrInvalid)
				}
			}

			return nil
		},
	)
}

// checkRecoveryDigests returns mfa.ErrInvalid unless ds holds
// mfa.RecoveryCodeCount distinct digests.
func checkRecoveryDigests(ds []mfa.Digest) error {
	if len(ds) != mfa.RecoveryCodeCount {
		return fmt.Errorf("%w: %d recovery codes, want %d", mfa.ErrInvalid, len(ds), mfa.RecoveryCodeCount)
	}

	seen := make(map[mfa.Digest]bool, len(ds))

	for _, d := range ds {
		if seen[d] {
			return fmt.Errorf("%w: a recovery code is repeated", mfa.ErrInvalid)
		}

		seen[d] = true
	}

	return nil
}

// UseRecoveryCode implements mfa.RecoveryCodeStore.
func (s *Store) UseRecoveryCode(
	ctx context.Context, personID string, d mfa.Digest, e, denial audit.Entry,
) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	left := 0

	err := s.inPersonAuditedTx(
		ctx,
		personID,
		mfa.ErrInvalid,
		&personEntries{success: e, denial: denial, before: nil},
		func(q *db.Queries) error {
			n, err := q.DeleteMFARecoveryCode(
				ctx,
				db.DeleteMFARecoveryCodeParams{PersonID: personID, Digest: d.String()},
			)
			if err != nil {
				return fmt.Errorf("delete recovery code: %w", err)
			}

			if n != 1 {
				// The delete wrote nothing, so the refusal commits the denial
				// entry only.
				return refusal{mfa.ErrNotFound}
			}

			count, err := q.CountMFARecoveryCodes(ctx, personID)
			if err != nil {
				return fmt.Errorf("count recovery codes: %w", err)
			}

			left = int(count)

			return nil
		},
	)
	if err != nil {
		return 0, err
	}

	return left, nil
}

// RecoveryCodesLeft implements mfa.RecoveryCodeStore.
func (s *Store) RecoveryCodesLeft(ctx context.Context, personID string) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	n, err := s.queries.CountMFARecoveryCodes(ctx, personID)
	if err != nil {
		return 0, fmt.Errorf("count recovery codes: %w", err)
	}

	return int(n), nil
}
