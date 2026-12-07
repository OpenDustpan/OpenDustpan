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
	"opendustpan.org/opendustpan/pkg/session"
)

var _ mfa.PendingStore = (*Store)(nil)

// CreatePending implements mfa.PendingStore. The call has no audit entry, so
// a refusal of a principal that is not a person writes none.
func (s *Store) CreatePending(ctx context.Context, p mfa.Pending, d mfa.Digest) error {
	// Defense in depth: the service builds the value from its own checks.
	// This check does not rely on it, and the table checks the same bounds.
	if err := p.Validate(); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inTx(ctx, func(q *db.Queries) error {
		// Defense in depth: the service of the later change mfa checks the
		// kind of the principal too. This guard does not rely on that check.
		// CreatePending has no entry parameter, so its refusal writes no
		// entry.
		if err := requirePerson(ctx, q, p.PersonID, mfa.ErrInvalid); err != nil {
			return err
		}

		n, err := q.CreateMFAPendingSignIn(ctx, db.CreateMFAPendingSignInParams{
			Digest:      d.String(),
			ID:          p.ID,
			PersonID:    p.PersonID,
			Method:      string(p.Method),
			SourceIp:    p.SourceIP,
			UserAgent:   p.UserAgent,
			EnrollsOnly: p.EnrollsOnly,
			CreatedAtMs: codec.Millis(p.CreatedAt),
			FirstAtMs:   codec.Millis(p.FirstAt),
			ExpiresAtMs: codec.Millis(p.ExpiresAt),
		})
		if err != nil {
			return fmt.Errorf("insert pending sign-in: %w", err)
		}

		if n != 1 {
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

// livePending returns the pending sign-in d that is not expired at the time
// at and not void.
func livePending(ctx context.Context, q *db.Queries, d mfa.Digest, at time.Time) (mfa.Pending, error) {
	r, err := q.GetMFAPendingSignIn(ctx, d.String())
	if errors.Is(err, sql.ErrNoRows) {
		return mfa.Pending{}, mfa.ErrNotFound
	}

	if err != nil {
		return mfa.Pending{}, fmt.Errorf("select pending sign-in: %w", err)
	}

	if r.ExpiresAtMs <= codec.Millis(at) {
		return mfa.Pending{}, mfa.ErrNotFound
	}

	if r.Failures >= mfa.PendingMaxFailures {
		return mfa.Pending{}, mfa.ErrVoid
	}

	return pendingOf(r), nil
}

func pendingOf(r db.MfaPendingSignIn) mfa.Pending {
	return mfa.Pending{
		CreatedAt:   codec.FromMillis(r.CreatedAtMs),
		ExpiresAt:   codec.FromMillis(r.ExpiresAtMs),
		FirstAt:     codec.FromMillis(r.FirstAtMs),
		ID:          r.ID,
		PersonID:    r.PersonID,
		Method:      mfa.FirstMethod(r.Method),
		SourceIP:    r.SourceIp,
		UserAgent:   r.UserAgent,
		Failures:    int(r.Failures),
		EnrollsOnly: r.EnrollsOnly,
	}
}

// FailPending implements mfa.PendingStore.
func (s *Store) FailPending(ctx context.Context, d mfa.Digest, at time.Time) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	count := 0

	err := s.inTx(ctx, func(q *db.Queries) error {
		if _, err := livePending(ctx, q, d, at); err != nil {
			return err
		}

		n, err := q.FailMFAPendingSignIn(ctx, db.FailMFAPendingSignInParams{
			Digest:      d.String(),
			MaxFailures: mfa.PendingMaxFailures,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return mfa.ErrVoid
		}

		if err != nil {
			return fmt.Errorf("count pending sign-in failure: %w", err)
		}

		count = int(n)

		return nil
	})
	if err != nil {
		return 0, err
	}

	return count, nil
}

// pendingKey names the pending sign-in of one lookup at the time at.
type pendingKey struct {
	digest mfa.Digest
	at     time.Time
}

// CompletePending implements mfa.PendingStore. The pending sign-in, the
// session and the entry change together, or none does.
func (s *Store) CompletePending(
	ctx context.Context, d mfa.Digest, at time.Time, c *mfa.Completion,
) (mfa.Pending, error) {
	// Defense in depth: mfa.NewCompletion refuses these parts, but a zero
	// Completion is a valid Go value. This check does not rely on the
	// constructor, so that a zero value makes no session.
	if c == nil {
		return mfa.Pending{}, fmt.Errorf("%w: no completion", mfa.ErrInvalid)
	}

	ss, sd, e := c.Session(), c.Digest(), c.Entry()

	if ss.ID == "" || sd == (session.Digest{}) || e.Action == "" {
		return mfa.Pending{}, fmt.Errorf("%w: the completion is not complete", mfa.ErrInvalid)
	}

	if err := ss.Validate(); err != nil {
		return mfa.Pending{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var done mfa.Pending

	err := s.inAuditedTx(ctx, e, func(q *db.Queries) error {
		var err error

		done, err = completePendingIn(ctx, q, pendingKey{digest: d, at: at}, c)

		return err
	})
	if err != nil {
		return mfa.Pending{}, err
	}

	return done, nil
}

// completePendingIn stores the session of c for the pending sign-in in one
// transaction of q, after the person guard accepts its person.
func completePendingIn(
	ctx context.Context, q *db.Queries, key pendingKey, c *mfa.Completion,
) (mfa.Pending, error) {
	p, err := livePending(ctx, q, key.digest, key.at)
	if err != nil {
		return mfa.Pending{}, err
	}

	if personErr := requirePerson(ctx, q, p.PersonID, mfa.ErrInvalid); personErr != nil {
		return mfa.Pending{}, personErr
	}

	ss, sd := c.Session(), c.Digest()

	if ss.PrincipalID != p.PersonID {
		return mfa.Pending{}, fmt.Errorf(
			"%w: the session names another person than the pending sign-in",
			mfa.ErrInvalid,
		)
	}

	n, deleteErr := q.DeleteMFAPendingSignIn(ctx, key.digest.String())
	if deleteErr != nil {
		return mfa.Pending{}, fmt.Errorf("delete pending sign-in: %w", deleteErr)
	}

	if n != 1 {
		return mfa.Pending{}, mfa.ErrNotFound
	}

	if sessionErr := insertSession(ctx, q, ss, sd); sessionErr != nil {
		return mfa.Pending{}, sessionErr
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

		n, err = q.DeleteExpiredMFAPendingSignIns(ctx, codec.Millis(at))
		if err != nil {
			return fmt.Errorf("prune pending sign-ins: %w", err)
		}

		return nil
	})
	if err != nil {
		return 0, err
	}

	return n, nil
}
