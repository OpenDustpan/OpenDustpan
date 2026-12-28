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
	"opendustpan.org/opendustpan/pkg/session"
)

var _ mfa.PendingStore = (*Store)(nil)

// CreatePending implements mfa.PendingStore. A refusal of a principal that
// is not a person, and a digest in use, store the entry denial. A value that
// Pending.Validate refuses stores no entry.
func (s *Store) CreatePending(ctx context.Context, p mfa.Pending, d mfa.Digest, denial audit.Entry) error {
	// Defense in depth: the service builds the value from its own checks.
	// This check does not rely on it, and the table checks the same bounds.
	if err := p.Validate(); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inEntriesTx(ctx, nil, denial, func(q *db.Queries) error {
		// Defense in depth: the service checks the kind of the principal
		// too. This guard does not rely on that check.
		if err := personRefusal(ctx, q, p.PersonID, mfa.ErrInvalid); err != nil {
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
			return refusal{mfa.ErrAlreadyExists}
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
func (s *Store) FailPending(ctx context.Context, d mfa.Digest, at time.Time, denial audit.Entry) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	count := 0

	err := s.inEntriesTx(ctx, &denial, denial, func(q *db.Queries) error {
		if _, err := livePending(ctx, q, d, at); err != nil {
			return pendingRefusal(err)
		}

		n, err := q.FailMFAPendingSignIn(ctx, db.FailMFAPendingSignInParams{
			Digest:      d.String(),
			MaxFailures: mfa.PendingMaxFailures,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return refusal{mfa.ErrVoid}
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

// pendingRefusal makes the refusal of a pending sign-in that is not there,
// expired or void, so that the denial entry commits. Any other error rolls
// back.
func pendingRefusal(err error) error {
	if errors.Is(err, mfa.ErrNotFound) || errors.Is(err, mfa.ErrVoid) {
		return refusal{err}
	}

	return err
}

// pendingKey names the pending sign-in of one lookup at the time at.
type pendingKey struct {
	digest mfa.Digest
	at     time.Time
}

// CompletePending implements mfa.PendingStore. The pending sign-in, the
// session and the entry change together, or none does. A refusal stores the
// entry denial and nothing else.
func (s *Store) CompletePending(
	ctx context.Context, d mfa.Digest, at time.Time, c *mfa.Completion, denial audit.Entry,
) (mfa.Pending, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// The entry of c is checked before the first write, when c has one. A
	// completion with no action has no entry to check: its refusal below
	// stores denial.
	var success *audit.Entry

	if c != nil {
		if e := c.Entry(); e.Action != "" {
			success = &e
		}
	}

	var done mfa.Pending

	err := s.inEntriesTx(ctx, success, denial, func(q *db.Queries) error {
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
// transaction of q, after the person guard accepts its person. Each refusal
// comes before the first write of the function, or after a write that the
// function does not make for it, so that the commit of a refusal stores
// nothing but the denial entry. The session comes before the delete of the
// pending sign-in for this reason: the insert of a refused session writes
// nothing.
func completePendingIn(
	ctx context.Context, q *db.Queries, key pendingKey, c *mfa.Completion,
) (mfa.Pending, error) {
	ss, sd, err := completionParts(c)
	if err != nil {
		return mfa.Pending{}, err
	}

	p, err := pendingOfPerson(ctx, q, key, ss.PrincipalID)
	if err != nil {
		return mfa.Pending{}, err
	}

	if _, sessionErr := insertSession(ctx, q, ss, sd); sessionErr != nil {
		if isSessionRefusal(sessionErr) {
			return mfa.Pending{}, refusal{sessionErr}
		}

		return mfa.Pending{}, sessionErr
	}

	n, deleteErr := q.DeleteMFAPendingSignIn(ctx, key.digest.String())
	if deleteErr != nil {
		return mfa.Pending{}, fmt.Errorf("delete pending sign-in: %w", deleteErr)
	}

	// The read of livePending and this delete run in one write transaction,
	// so n is 1. A plain error rolls back the session that the insert made.
	if n != 1 {
		return mfa.Pending{}, fmt.Errorf("%w: the pending sign-in is gone", mfa.ErrNotFound)
	}

	return p, nil
}

// completionParts returns the session and the session digest of c. It returns
// a refusal for a nil c, a part that is zero, and a session that fails
// Validate.
//
// Defense in depth: mfa.NewCompletion refuses these parts, but a nil pointer
// and a zero Completion are valid Go values. These checks do not rely on the
// constructor, so that such a value makes no session.
func completionParts(c *mfa.Completion) (session.Session, session.Digest, error) {
	if c == nil {
		return session.Session{}, session.Digest{}, refusal{fmt.Errorf("%w: no completion", mfa.ErrInvalid)}
	}

	ss, sd, e := c.Session(), c.Digest(), c.Entry()

	if ss.ID == "" || sd == (session.Digest{}) || e.Action == "" {
		return session.Session{}, session.Digest{}, refusal{
			fmt.Errorf("%w: the completion is not complete", mfa.ErrInvalid),
		}
	}

	if err := ss.Validate(); err != nil {
		return session.Session{}, session.Digest{}, refusal{err}
	}

	return ss, sd, nil
}

// pendingOfPerson returns the pending sign-in of key when it is live, its
// person is a person that exists, and that person is personID. Each refusal
// writes nothing.
func pendingOfPerson(ctx context.Context, q *db.Queries, key pendingKey, personID string) (mfa.Pending, error) {
	p, err := livePending(ctx, q, key.digest, key.at)
	if errors.Is(err, mfa.ErrNotFound) || errors.Is(err, mfa.ErrVoid) {
		return mfa.Pending{}, refusal{err}
	}

	if err != nil {
		return mfa.Pending{}, err
	}

	if personErr := personRefusal(ctx, q, p.PersonID, mfa.ErrInvalid); personErr != nil {
		return mfa.Pending{}, personErr
	}

	if personID != p.PersonID {
		return mfa.Pending{}, refusal{fmt.Errorf(
			"%w: the session names another person than the pending sign-in",
			mfa.ErrInvalid,
		)}
	}

	return p, nil
}

// isSessionRefusal reports whether err is a refusal of the session insert
// that changed nothing, and not a failure of the database.
func isSessionRefusal(err error) bool {
	return errors.Is(err, session.ErrAlreadyExists) ||
		errors.Is(err, session.ErrPrincipalNotFound) ||
		errors.Is(err, session.ErrPrincipalDisabled) ||
		errors.Is(err, session.ErrGenerationChanged)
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
