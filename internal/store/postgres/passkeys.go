package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/generationstore"
	"opendustpan.org/opendustpan/internal/store/passkeystore"
	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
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

	return s.changePasskeys(ctx, p.PersonID, generation, e, func(tx serverAuditTx) error {
		return passkeystore.AddPasskey(ctx, passkeyTx{q: tx.q}, p)
	})
}

// changePasskeys runs fn, which changes the passkeys of the person personID,
// and appends e. It adds 1 to the session generation of the person in the same
// transaction and returns the new generation, so no change of a passkey leaves
// an earlier session of the person valid. It also ends the open enrollment code
// of the person: a code from before the change is no proof after it.
func (s *Store) changePasskeys(
	ctx context.Context, personID string, expected uint64, e audit.Entry, fn func(tx serverAuditTx) error,
) (uint64, error) {
	var generation uint64

	err := s.inAuditedTxOf(ctx, &e, func(tx serverAuditTx) error {
		if err := endCodeOfFactor(ctx, tx, personID, e); err != nil {
			return err
		}

		if err := fn(tx); err != nil {
			return err
		}

		var err error

		generation, err = bumpFor(ctx, tx, generationstore.Request{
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
	return passkeystore.Passkeys(ctx, passkeyTx{q: s.queries}, personID)
}

// PasskeyByCredentialID implements mfa.PasskeyStore.
func (s *Store) PasskeyByCredentialID(ctx context.Context, id []byte) (mfa.Passkey, error) {
	return passkeystore.ByCredentialID(ctx, passkeyTx{q: s.queries}, id)
}

// errPasskeyCounterRegressed reports a passkey use that found a counter
// regression. The first transaction of RecordUse returns it to roll back, so
// the suspension and its entry run in the locked transaction that follows.
var errPasskeyCounterRegressed = errors.New("passkey counter regressed")

// RecordUse implements mfa.PasskeyStore. A regression suspends the passkey
// and appends its entry in one transaction, and then returns
// mfa.ErrCounterRegressed.
//
// A use with no regression runs in one transaction that updates the counter
// and takes no lock, so a sign-in never waits for the installation-wide lock
// of @server. When that transaction finds a regression, it rolls back, and a
// second transaction takes the lock of @server first and then suspends the
// passkey and appends the entry. It returns nil when that second transaction
// finds no regression, because a concurrent use moved the counter first.
func (s *Store) RecordUse(ctx context.Context, u mfa.PasskeyUse, regressed audit.Entry) error {
	if err := validServerEntry(regressed); err != nil {
		return err
	}

	err := s.inTx(ctx, func(q *db.Queries) error {
		suspended, useErr := passkeystore.RecordUse(ctx, passkeyTx{q: q}, u)
		if useErr != nil {
			return useErr
		}

		if suspended {
			return errPasskeyCounterRegressed
		}

		return nil
	})
	if err == nil {
		return nil
	}

	if !errors.Is(err, errPasskeyCounterRegressed) {
		return err
	}

	var suspended bool

	err = s.inServerAuditTx(ctx, func(tx serverAuditTx) error {
		// The regression check depends on the stored row, so read it again
		// under the lock.
		var useErr error

		suspended, useErr = passkeystore.RecordUse(ctx, passkeyTx(tx), u)
		if useErr != nil {
			return useErr
		}

		if !suspended {
			return nil
		}

		if _, appendErr := appendServerEntry(ctx, tx, regressed); appendErr != nil {
			return fmt.Errorf("append audit entry: %w", appendErr)
		}

		return nil
	})
	if err != nil {
		return err
	}

	if !suspended {
		return nil
	}

	return mfa.ErrCounterRegressed
}

// RemovePasskey implements mfa.PasskeyStore.
func (s *Store) RemovePasskey(
	ctx context.Context, personID, id string, generation uint64, e audit.Entry,
) (uint64, error) {
	return s.changePasskeys(ctx, personID, generation, e, func(tx serverAuditTx) error {
		return passkeystore.RemovePasskey(ctx, passkeyTx{q: tx.q}, personID, id)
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

	_, err := s.changePasskeys(ctx, personID, 0, e, func(tx serverAuditTx) error {
		return passkeystore.RotatePasskey(ctx, passkeyTx{q: tx.q}, personID, oldID, next)
	})

	return err
}

// AddBreakGlassPerson implements mfa.PasskeyStore. It takes the lock of the
// scope @server first, so the person, its first passkey and the entry commit
// in one transaction, or none of them does. The entry names both records: its
// object is the principal reference and its changes name the first passkey.
func (s *Store) AddBreakGlassPerson(
	ctx context.Context, p principal.Principal, first mfa.Passkey, e audit.Entry,
) error {
	// Defense in depth: the service builds the entry in the server scope with
	// the principal reference and the passkey ID. This check does not rely on
	// it, so that a new caller cannot write the entry to another scope or with
	// an invalid entry.
	if err := validServerEntry(e); err != nil {
		return err
	}

	return s.inServerAuditTx(ctx, func(tx serverAuditTx) error {
		if err := passkeystore.AddBreakGlassPerson(ctx, passkeyTx(tx), p, first); err != nil {
			return err
		}

		if _, err := appendServerEntry(ctx, tx, e); err != nil {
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

	return s.inTx(ctx, func(q *db.Queries) error {
		return passkeystore.CreateChallenge(ctx, passkeyTx{q: q}, c, d)
	})
}

// TakeChallenge implements mfa.PasskeyStore. The delete of a challenge that
// expired commits too.
func (s *Store) TakeChallenge(ctx context.Context, d mfa.Digest, at time.Time) (mfa.Challenge, error) {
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
	if errors.Is(err, pgx.ErrNoRows) {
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

func (t passkeyTx) LockSignInChallenges(ctx context.Context) error {
	return passkeyErr(t.q.LockPasskeySignInChallenges(ctx))
}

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
