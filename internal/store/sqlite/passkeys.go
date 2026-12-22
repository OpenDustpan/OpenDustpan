package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/generationstore"
	"opendustpan.org/opendustpan/internal/store/passkeystore"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/internal/store/storeerr"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/mfa"
	"opendustpan.org/opendustpan/pkg/principal"
	"opendustpan.org/opendustpan/pkg/session"
)

var _ mfa.PasskeyStore = (*Store)(nil)

// AddPasskey implements mfa.PasskeyStore.
func (s *Store) AddPasskey(ctx context.Context, p mfa.Passkey, generation uint64, e audit.Entry) (uint64, error) {
	if err := p.Validate(); err != nil {
		return 0, err
	}

	return s.changePasskeys(ctx, p.PersonID, generation, e, func(q *db.Queries) error {
		return passkeystore.AddPasskey(ctx, passkeyTx{q: q}, p)
	})
}

// changePasskeys runs fn, which changes the passkeys of the person personID,
// and appends e. It adds 1 to the session generation of the person in the same
// transaction and returns the new generation, so no change of a passkey leaves
// an earlier session of the person valid. It also ends the open enrollment code
// of the person: a code from before the change is no proof after it.
func (s *Store) changePasskeys(
	ctx context.Context, personID string, expected uint64, e audit.Entry, fn func(q *db.Queries) error,
) (uint64, error) {
	// The callers do not take this lock: a second read lock of one goroutine
	// deadlocks with a restore that waits for the write lock.
	s.mu.RLock()
	defer s.mu.RUnlock()

	var generation uint64

	err := s.inAuditedTxOf(ctx, &e, func(q *db.Queries) error {
		if err := endCodeOfFactor(ctx, q, personID, e); err != nil {
			return err
		}

		if err := fn(q); err != nil {
			return err
		}

		var err error

		generation, err = bumpFor(ctx, q, generationstore.Request{
			ID: personID, Cause: session.BumpFactor, Expected: expected,
		}, &e)

		return err
	})
	if err != nil {
		return 0, err
	}

	return generation, nil
}

// Passkeys implements mfa.PasskeyStore.
func (s *Store) Passkeys(ctx context.Context, personID string) ([]mfa.Passkey, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return passkeystore.Passkeys(ctx, passkeyTx{q: s.queries}, personID)
}

// PasskeyByCredentialID implements mfa.PasskeyStore.
func (s *Store) PasskeyByCredentialID(ctx context.Context, id []byte) (mfa.Passkey, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return passkeystore.ByCredentialID(ctx, passkeyTx{q: s.queries}, id)
}

// RecordUse implements mfa.PasskeyStore. A regression commits the
// suspension and its entry, and then returns mfa.ErrCounterRegressed.
func (s *Store) RecordUse(ctx context.Context, u mfa.PasskeyUse, regressed audit.Entry) error {
	if err := validServerEntry(regressed); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	suspended := false

	err := s.inTx(ctx, func(q *db.Queries) error {
		var err error

		suspended, err = passkeystore.RecordUse(ctx, passkeyTx{q: q}, u)
		if err != nil || !suspended {
			return err
		}

		if _, err := appendAuditEntry(ctx, q, regressed); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		return nil
	})
	if err != nil {
		return err
	}

	if suspended {
		return mfa.ErrCounterRegressed
	}

	return nil
}

// RemovePasskey implements mfa.PasskeyStore.
func (s *Store) RemovePasskey(
	ctx context.Context, personID, id string, generation uint64, e audit.Entry,
) (uint64, error) {
	return s.changePasskeys(ctx, personID, generation, e, func(q *db.Queries) error {
		return passkeystore.RemovePasskey(ctx, passkeyTx{q: q}, personID, id)
	})
}

// RotatePasskey implements mfa.PasskeyStore.
func (s *Store) RotatePasskey(ctx context.Context, personID, oldID string, next mfa.Passkey, e audit.Entry) error {
	// Defense in depth: the handler decodes the body and the service validates
	// next too. This check does not rely on them, so that a new caller cannot
	// store a passkey that no store must hold.
	if err := next.Validate(); err != nil {
		return err
	}

	_, err := s.changePasskeys(ctx, personID, 0, e, func(q *db.Queries) error {
		return passkeystore.RotatePasskey(ctx, passkeyTx{q: q}, personID, oldID, next)
	})

	return err
}

// AddBreakGlassPerson implements mfa.PasskeyStore. The person, its first
// passkey and the entry commit in one transaction, or none of them does. The
// entry names both records: its object is the principal reference and its
// changes name the first passkey.
func (s *Store) AddBreakGlassPerson(
	ctx context.Context, p principal.Principal, first mfa.Passkey, e audit.Entry,
) error {
	// Defense in depth: the service builds the entry in the server scope with
	// the principal reference and the passkey ID. This check does not rely on
	// it. It does not rely on the append of the entry either, which does not
	// refuse an entry of another scope. A new caller therefore cannot write
	// the entry to another scope or with an invalid entry.
	if err := validServerEntry(e); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inTx(ctx, func(q *db.Queries) error {
		if err := passkeystore.AddBreakGlassPerson(ctx, passkeyTx{q: q}, p, first); err != nil {
			return err
		}

		if _, err := appendAuditEntry(ctx, q, e); err != nil {
			return fmt.Errorf("append audit entry: %w", err)
		}

		return nil
	})
}

// CreateChallenge implements mfa.PasskeyStore.
func (s *Store) CreateChallenge(ctx context.Context, c mfa.Challenge, d mfa.Digest) error {
	if err := c.Validate(); err != nil {
		return err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.inTx(ctx, func(q *db.Queries) error {
		return passkeystore.CreateChallenge(ctx, passkeyTx{q: q}, c, d)
	})
}

// TakeChallenge implements mfa.PasskeyStore. The delete of a challenge that
// expired commits too.
func (s *Store) TakeChallenge(ctx context.Context, d mfa.Digest, at time.Time) (mfa.Challenge, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	var taken passkeystore.Taken

	err := s.inTx(ctx, func(q *db.Queries) error {
		var err error

		taken, err = passkeystore.TakeChallenge(ctx, passkeyTx{q: q}, d, at)

		return err
	})
	if err != nil {
		return mfa.Challenge{}, err
	}

	if taken.Refused != nil {
		return mfa.Challenge{}, taken.Refused
	}

	return taken.Challenge, nil
}

// passkeyTx is the passkeystore.Tx of the queries q.
type passkeyTx struct {
	q *db.Queries
}

// passkeyErr maps the no-rows error of the driver to passkeystore.ErrNoRow
// and each other error to mfa.ErrUnavailable, without driver text.
func passkeyErr(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return passkeystore.ErrNoRow
	}

	if err != nil {
		return storeerr.Sentinel(mfa.ErrUnavailable, err)
	}

	return nil
}

func (t passkeyTx) LockPrincipal(ctx context.Context, id string) (passkeystore.Principal, error) {
	r, err := t.q.GetLocalUserPrincipal(ctx, id)
	if err != nil {
		return passkeystore.Principal{}, passkeyErr(err)
	}

	return passkeystore.Principal{Kind: r.Kind, BreakGlass: r.BreakGlass}, nil
}

func (t passkeyTx) LocalUserOf(ctx context.Context, principalID string) (passkeystore.LocalUser, error) {
	r, err := t.q.GetLocalUserByPrincipal(ctx, principalID)
	if err != nil {
		return passkeystore.LocalUser{}, passkeyErr(err)
	}

	return passkeystore.LocalUser{PasswordHash: r.PasswordHash, Demo: r.Demo}, nil
}

func (t passkeyTx) CountPasskeys(ctx context.Context, principalID string) (int64, error) {
	n, err := t.q.CountPasskeys(ctx, principalID)

	return n, passkeyErr(err)
}

func (t passkeyTx) CountLivePasskeys(ctx context.Context, principalID string) (int64, error) {
	n, err := t.q.CountLivePasskeys(ctx, principalID)

	return n, passkeyErr(err)
}

func (t passkeyTx) CreatePasskey(ctx context.Context, r passkeystore.Row) (int64, error) {
	n, err := t.q.CreatePasskey(ctx, db.CreatePasskeyParams{
		ID:             r.ID,
		PrincipalID:    r.PrincipalID,
		Name:           r.Name,
		CredentialID:   r.CredentialID,
		PublicKey:      r.PublicKey,
		Transports:     r.Transports,
		Aaguid:         r.AAGUID,
		SignCount:      r.SignCount,
		BackupEligible: r.BackupEligible,
		CreatedAtMs:    r.CreatedAtMs,
	})

	return n, passkeyErr(err)
}

func (t passkeyTx) CreatePrincipal(ctx context.Context, p principal.Principal) (int64, error) {
	n, err := t.q.CreatePrincipal(ctx, db.CreatePrincipalParams{
		ID:          p.ID,
		Subject:     p.Subject,
		DisplayName: p.DisplayName,
		Kind:        string(p.Kind),
		Source:      string(p.Source),
		CreatedAtMs: codec.Millis(p.CreatedAt),
		UpdatedAtMs: codec.Millis(p.UpdatedAt),
		Namespace:   p.Namespace.String(),
		BreakGlass:  p.BreakGlass,
	})

	return n, passkeyErr(err)
}

// passkeyRow returns the shared row of a passkey row.
func passkeyRow(r db.Passkey) passkeystore.Row {
	return passkeystore.Row{
		ID:             r.ID,
		PrincipalID:    r.PrincipalID,
		Name:           r.Name,
		Transports:     r.Transports,
		CredentialID:   r.CredentialID,
		PublicKey:      r.PublicKey,
		AAGUID:         r.Aaguid,
		SignCount:      r.SignCount,
		CreatedAtMs:    r.CreatedAtMs,
		LastUsedAtMs:   r.LastUsedAtMs,
		SuspendedAtMs:  r.SuspendedAtMs,
		BackupEligible: r.BackupEligible,
	}
}

func (t passkeyTx) PasskeyByID(ctx context.Context, id string) (passkeystore.Row, error) {
	r, err := t.q.GetPasskey(ctx, id)
	if err != nil {
		return passkeystore.Row{}, passkeyErr(err)
	}

	return passkeyRow(r), nil
}

func (t passkeyTx) PasskeyByCredentialID(ctx context.Context, credentialID []byte) (passkeystore.Row, error) {
	r, err := t.q.GetPasskeyByCredentialID(ctx, credentialID)
	if err != nil {
		return passkeystore.Row{}, passkeyErr(err)
	}

	return passkeyRow(r), nil
}

func (t passkeyTx) ListPasskeys(ctx context.Context, principalID string) ([]passkeystore.Row, error) {
	rows, err := t.q.ListPasskeys(ctx, principalID)
	if err != nil {
		return nil, passkeyErr(err)
	}

	out := make([]passkeystore.Row, 0, len(rows))
	for i := range rows {
		out = append(out, passkeyRow(rows[i]))
	}

	return out, nil
}

func (t passkeyTx) DeletePasskey(ctx context.Context, id, principalID string) (int64, error) {
	n, err := t.q.DeletePasskey(ctx, db.DeletePasskeyParams{ID: id, PrincipalID: principalID})

	return n, passkeyErr(err)
}

func (t passkeyTx) RecordUse(ctx context.Context, id string, signCount, atMs int64) (int64, error) {
	n, err := t.q.RecordPasskeyUse(ctx, db.RecordPasskeyUseParams{SignCount: signCount, AtMs: atMs, ID: id})

	return n, passkeyErr(err)
}

func (t passkeyTx) Suspend(ctx context.Context, id string, atMs int64) (int64, error) {
	n, err := t.q.SuspendPasskey(ctx, db.SuspendPasskeyParams{AtMs: atMs, ID: id})

	return n, passkeyErr(err)
}

func (t passkeyTx) CreateChallenge(ctx context.Context, r passkeystore.ChallengeRow) (int64, error) {
	n, err := t.q.CreatePasskeyChallenge(ctx, db.CreatePasskeyChallengeParams{
		Digest:      r.Digest,
		Kind:        r.Kind,
		PrincipalID: r.PrincipalID,
		PendingID:   r.PendingID,
		SessionID:   r.SessionID,
		Source:      r.Source,
		SourceGroup: r.SourceGroup,
		CreatedAtMs: r.CreatedAtMs,
		ExpiresAtMs: r.ExpiresAtMs,
	})

	return n, passkeyErr(err)
}

func (t passkeyTx) CountOpenChallenges(ctx context.Context, kind string, atMs int64) (int64, error) {
	n, err := t.q.CountOpenPasskeyChallenges(ctx, db.CountOpenPasskeyChallengesParams{Kind: kind, ExpiresAtMs: atMs})

	return n, passkeyErr(err)
}

func (t passkeyTx) CountOpenChallengesBySource(
	ctx context.Context, kind, source string, atMs int64,
) (int64, error) {
	n, err := t.q.CountOpenPasskeyChallengesBySource(ctx, db.CountOpenPasskeyChallengesBySourceParams{
		Kind: kind, Source: source, ExpiresAtMs: atMs,
	})

	return n, passkeyErr(err)
}

// LockSignInChallenges does nothing: the write transactions of this store run
// one at a time, so a count and the insert after it are one step.
func (t passkeyTx) LockSignInChallenges(context.Context) error { return nil }

func (t passkeyTx) CountOpenChallengesBySourceGroup(
	ctx context.Context, kind, group string, atMs int64,
) (int64, error) {
	n, err := t.q.CountOpenPasskeyChallengesBySourceGroup(ctx, db.CountOpenPasskeyChallengesBySourceGroupParams{
		Kind: kind, SourceGroup: group, ExpiresAtMs: atMs,
	})

	return n, passkeyErr(err)
}

func (t passkeyTx) DeleteExpiredChallenges(ctx context.Context, atMs int64) (int64, error) {
	n, err := t.q.DeleteExpiredPasskeyChallenges(ctx, atMs)

	return n, passkeyErr(err)
}

func (t passkeyTx) TakeChallenge(ctx context.Context, digest string) (passkeystore.ChallengeRow, error) {
	r, err := t.q.TakePasskeyChallenge(ctx, digest)
	if err != nil {
		return passkeystore.ChallengeRow{}, passkeyErr(err)
	}

	return passkeystore.ChallengeRow{
		Digest:      r.Digest,
		Kind:        r.Kind,
		PrincipalID: r.PrincipalID,
		PendingID:   r.PendingID,
		SessionID:   r.SessionID,
		Source:      r.Source,
		SourceGroup: r.SourceGroup,
		CreatedAtMs: r.CreatedAtMs,
		ExpiresAtMs: r.ExpiresAtMs,
	}, nil
}
