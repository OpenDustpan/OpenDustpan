package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/mfa"
)

var _ mfa.PendingStore = (*Store)(nil)

// CreatePending implements mfa.PendingStore. The store keeps the digest of the
// secret, as 64 lowercase hex digits, and never the secret.
func (s *Store) CreatePending(ctx context.Context, p mfa.Pending, d mfa.Digest) error {
	// Defense in depth: the service builds and checks the pending sign-in
	// too; this check stays so that a new caller cannot skip it, and it does
	// not rely on the service or on the CHECK clauses of the schema.
	if err := p.Validate(); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inTx(ctx, func(q *db.Queries) error {
		// CreatePending has no entry parameter, so its refusal of a principal
		// that is not a person writes no entry, and the transaction rolls back.
		if err := requirePerson(ctx, q, p.PersonID, mfa.ErrInvalid); err != nil {
			return err
		}

		n, err := q.CreatePendingSignIn(ctx, db.CreatePendingSignInParams{
			Digest:      d.String(),
			ID:          p.ID,
			PersonID:    p.PersonID,
			Method:      string(p.Method),
			EnrollsOnly: codec.Flag(p.EnrollsOnly),
			SourceIp:    p.SourceIP,
			UserAgent:   p.UserAgent,
			FirstAtMs:   codec.Millis(p.FirstAt),
			CreatedAtMs: codec.Millis(p.CreatedAt),
			ExpiresAtMs: codec.Millis(p.ExpiresAt),
		})
		if err != nil {
			return fmt.Errorf("insert the pending sign-in: %w", err)
		}

		if n == 0 {
			return mfa.ErrAlreadyExists
		}

		return nil
	})
}

// PendingByDigest implements mfa.PendingStore.
func (s *Store) PendingByDigest(ctx context.Context, d mfa.Digest, at time.Time) (mfa.Pending, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return livePending(ctx, s.queries, d, at)
}

// livePending reads the pending sign-in d, and returns mfa.ErrNotFound for
// none or an expired one, and mfa.ErrVoid for one at the failure limit.
func livePending(ctx context.Context, q *db.Queries, d mfa.Digest, at time.Time) (mfa.Pending, error) {
	row, err := q.PendingSignInByDigest(ctx, db.PendingSignInByDigestParams{Digest: d.String(), AtMs: codec.Millis(at)})
	if errors.Is(err, sql.ErrNoRows) {
		return mfa.Pending{}, mfa.ErrNotFound
	}

	if err != nil {
		return mfa.Pending{}, fmt.Errorf("select the pending sign-in: %w", err)
	}

	p := mfa.Pending{
		CreatedAt:   codec.FromMillis(row.CreatedAtMs),
		ExpiresAt:   codec.FromMillis(row.ExpiresAtMs),
		FirstAt:     codec.FromMillis(row.FirstAtMs),
		ID:          row.ID,
		PersonID:    row.PersonID,
		Method:      mfa.FirstMethod(row.Method),
		SourceIP:    row.SourceIp,
		UserAgent:   row.UserAgent,
		Failures:    int(row.Failures),
		EnrollsOnly: row.EnrollsOnly == 1,
	}

	// Defense in depth: CreatePending validates each pending sign-in before
	// the write, and the CHECK clauses of the table refuse a part of the bad
	// values. This check stays so that a row of another version or a row that
	// a second handle wrote is refused on read, and it does not rely on the
	// write path or on the schema. A stored row can have failures, so the copy
	// that Validate checks has none, and the count has its own check.
	if err := validStoredPending(p); err != nil {
		return mfa.Pending{}, err
	}

	if p.Failures >= mfa.PendingMaxFailures {
		return p, mfa.ErrVoid
	}

	return p, nil
}

// validStoredPending returns mfa.ErrInvalid for a stored pending sign-in that
// fails Pending.Validate, with its failure count set to 0, or that has a
// failure count below 0 or above mfa.PendingMaxFailures.
func validStoredPending(p mfa.Pending) error {
	// Defense in depth: the CHECK clause of the table refuses a negative count
	// too, so no row of the store reaches the lower bound of this check, and the
	// count statement of FailPending adds one only below the limit. The check
	// stays so that a row that a later schema or a later writer lets through is
	// refused, and it does not rely on the schema or on the count statement. An
	// internal test sends each value to the check directly.
	if p.Failures < 0 || p.Failures > mfa.PendingMaxFailures {
		return fmt.Errorf("%w: stored pending sign-in has a failure count out of range", mfa.ErrInvalid)
	}

	check := p
	check.Failures = 0

	if err := check.Validate(); err != nil {
		return fmt.Errorf("stored pending sign-in: %w", err)
	}

	return nil
}

// FailPending implements mfa.PendingStore. The count is one statement that
// adds one only below the limit, so no more than mfa.PendingMaxFailures calls
// pass, also at the same time.
func (s *Store) FailPending(ctx context.Context, d mfa.Digest, at time.Time) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	count := 0

	err := s.inTx(ctx, func(q *db.Queries) error {
		n, err := q.CountPendingSignInFailure(ctx, db.CountPendingSignInFailureParams{
			Digest:      d.String(),
			AtMs:        codec.Millis(at),
			MaxFailures: mfa.PendingMaxFailures,
		})
		if errors.Is(err, sql.ErrNoRows) {
			// The statement counted nothing: the sign-in is missing, expired
			// or void. Read it again to tell which.
			_, err = livePending(ctx, q, d, at)
			if err == nil {
				err = mfa.ErrNotFound
			}

			return err
		}

		if err != nil {
			return fmt.Errorf("count the failure: %w", err)
		}

		count = int(n)

		return nil
	})
	if err != nil {
		return 0, err
	}

	return count, nil
}

// CompletePending implements mfa.PendingStore. The session is written by
// insertSession, the code of CreateSession, so it meets each check of that
// method. A refusal rolls the transaction back, so the pending sign-in stays.
func (s *Store) CompletePending(
	ctx context.Context, d mfa.Digest, at time.Time, c mfa.Completion,
) (mfa.Pending, error) {
	ss := c.Session()

	// Defense in depth: only the constructor mfa.NewCompletion makes a
	// Completion, because its fields are unexported, and it refuses a
	// completion with no session ID, no digest or no action. The zero
	// Completion has none of them. Defense in depth: this check stays so that
	// the zero value never reaches the transaction. It does not rely on
	// mfa.NewCompletion having run, and it does not rely on the HTTP handler of
	// the second-factor sign-in, which checks the request before it calls the
	// service.
	if ss.ID == "" || c.Digest() == (mfa.Completion{}).Digest() || c.Entry().Action == "" {
		return mfa.Pending{}, fmt.Errorf(
			"%w: completion has no session ID, no session secret digest or no entry action",
			mfa.ErrInvalid,
		)
	}

	// Defense in depth: the service builds the session, and NewCompletion
	// checks that it has an ID. This check stays so that a session that a store must
	// not keep never reaches the transaction, and it does not rely on the
	// service or on the constructor.
	if err := ss.Validate(); err != nil {
		return mfa.Pending{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var p mfa.Pending

	err := s.inAuditedTx(ctx, c.Entry(), func(q *db.Queries) error {
		var err error

		p, err = livePending(ctx, q, d, at)
		if err != nil {
			return err
		}

		if p.PersonID != ss.PrincipalID {
			return fmt.Errorf("%w: the session names another person than the pending sign-in", mfa.ErrInvalid)
		}

		if n, err := q.DeletePendingSignIn(ctx, d.String()); err != nil {
			return fmt.Errorf("delete the pending sign-in: %w", err)
		} else if n != 1 {
			return mfa.ErrNotFound
		}

		return insertSession(ctx, q, ss, c.Digest())
	})
	if err != nil {
		return mfa.Pending{}, err
	}

	return p, nil
}

// PrunePending implements mfa.PendingStore.
func (s *Store) PrunePending(ctx context.Context, at time.Time) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var n int64

	err := s.inTx(ctx, func(q *db.Queries) error {
		var err error

		n, err = q.DeleteExpiredPendingSignIns(ctx, codec.Millis(at))
		if err != nil {
			return fmt.Errorf("delete the expired pending sign-ins: %w", err)
		}

		return nil
	})
	if err != nil {
		return 0, err
	}

	return n, nil
}
