package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/session"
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

	return s.inTx(ctx, func(q *db.Queries) error {
		if n, err := q.PrincipalExists(ctx, p.PersonID); err != nil {
			return fmt.Errorf("select person: %w", err)
		} else if n == 0 {
			return fmt.Errorf("%w: the person of the pending sign-in does not exist", mfa.ErrInvalid)
		}

		n, err := q.CreatePendingSignIn(ctx, db.CreatePendingSignInParams{
			Digest:      d.String(),
			ID:          p.ID,
			PersonID:    p.PersonID,
			Method:      string(p.Method),
			EnrollsOnly: p.EnrollsOnly,
			SourceIp:    p.SourceIP,
			UserAgent:   p.UserAgent,
			Failures:    0,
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
	return livePending(ctx, s.queries, d, at)
}

// livePending reads the pending sign-in d, and returns mfa.ErrNotFound for
// none or an expired one, and mfa.ErrVoid for one at the failure limit.
func livePending(ctx context.Context, q *db.Queries, d mfa.Digest, at time.Time) (mfa.Pending, error) {
	row, err := q.PendingSignInByDigest(ctx, db.PendingSignInByDigestParams{Digest: d.String(), AtMs: codec.Millis(at)})
	if errors.Is(err, pgx.ErrNoRows) {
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
		EnrollsOnly: row.EnrollsOnly,
	}

	if p.Failures >= mfa.PendingMaxFailures {
		return p, mfa.ErrVoid
	}

	return p, nil
}

// FailPending implements mfa.PendingStore. The count is one statement that
// adds one only below the limit, so no more than mfa.PendingMaxFailures calls
// pass, also at the same time: under READ COMMITTED the second statement
// waits for the row lock and tests the limit again.
func (s *Store) FailPending(ctx context.Context, d mfa.Digest, at time.Time) (int, error) {
	count := 0

	err := s.inTx(ctx, func(q *db.Queries) error {
		n, err := q.CountPendingSignInFailure(ctx, db.CountPendingSignInFailureParams{
			Digest:      d.String(),
			AtMs:        codec.Millis(at),
			MaxFailures: mfa.PendingMaxFailures,
		})
		if errors.Is(err, pgx.ErrNoRows) {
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
// The delete of the row is the use: of two calls at the same time, one
// deletes it.
func (s *Store) CompletePending(
	ctx context.Context, d mfa.Digest, at time.Time, c mfa.Completion,
) (mfa.Pending, error) {
	ss := c.Session()

	// Defense in depth: only the constructor mfa.NewCompletion makes a
	// Completion, because its fields are unexported, and it refuses a
	// completion with no session ID, no digest or no action. The zero
	// Completion has none of them. This check is the layer that keeps the
	// zero value out of the transaction, and it does not rely on the
	// constructor. A test package can make no Completion with a session ID
	// and a zero digest or no action, so the adapter test reaches this check
	// with the zero value only; TestNewCompletion in pkg/mfa covers the
	// digest and action rules.
	if ss.ID == "" || c.Digest() == (session.Digest{}) || c.Entry().Action == "" {
		return mfa.Pending{}, fmt.Errorf("%w: the completion is not made by NewCompletion", mfa.ErrInvalid)
	}

	// Defense in depth: the service builds the session, and NewCompletion
	// checks that it has an ID. This check stays so that a session that a store must
	// not keep never reaches the transaction, and it does not rely on the
	// service or on the constructor.
	if err := ss.Validate(); err != nil {
		return mfa.Pending{}, err
	}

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
