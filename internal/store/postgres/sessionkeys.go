package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"opendustpan.org/opendustpan/internal/store/postgres/internal/db"
	"opendustpan.org/opendustpan/internal/store/sessionkeystore"
	"opendustpan.org/opendustpan/pkg/audit"
	"opendustpan.org/opendustpan/pkg/session"
)

var _ session.KeyStore = (*Store)(nil)

// sessionKeyTx is the sessionkeystore.Tx of one transaction.
type sessionKeyTx struct {
	q   *db.Queries
	srv serverAuditTx
}

func (t sessionKeyTx) Insert(ctx context.Context, k session.WrappedKey) (bool, error) {
	n, err := t.q.InsertSessionKey(ctx, db.InsertSessionKeyParams{
		ID: k.ID, WrapperID: k.WrapperID, Ciphertext: k.Ciphertext, CreatedAtMs: k.CreatedAt.UnixMilli(),
		SealsFromMs: k.SealsFrom.UnixMilli(),
	})
	if err != nil {
		return false, fmt.Errorf("insert session key: %w", err)
	}

	return n == 1, nil
}

func (t sessionKeyTx) List(ctx context.Context) ([]session.WrappedKey, error) {
	return listSessionKeys(ctx, t.q)
}

func (t sessionKeyTx) RetiredAt(ctx context.Context, id string) (time.Time, bool, error) {
	at, err := t.q.GetSessionKeyRetiredAt(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}

	if err != nil {
		return time.Time{}, false, fmt.Errorf("select session key: %w", err)
	}

	if !at.Valid {
		return time.Time{}, true, nil
	}

	return time.UnixMilli(at.Int64).UTC(), true, nil
}

func (t sessionKeyTx) Retire(ctx context.Context, id string, at time.Time) (int64, error) {
	n, err := t.q.RetireSessionKey(ctx, db.RetireSessionKeyParams{RetiredAtMs: at.UnixMilli(), ID: id})
	if err != nil {
		return 0, fmt.Errorf("retire session key: %w", err)
	}

	return n, nil
}

func (t sessionKeyTx) SetSealsUntil(ctx context.Context, id string, until time.Time) error {
	v := pgtype.Int8{Int64: until.UnixMilli(), Valid: !until.IsZero()}
	if !v.Valid {
		v.Int64 = 0
	}

	if err := t.q.SetSessionKeySealsUntil(ctx, db.SetSessionKeySealsUntilParams{SealsUntilMs: v, ID: id}); err != nil {
		return fmt.Errorf("update session key: %w", err)
	}

	return nil
}

func (t sessionKeyTx) Append(ctx context.Context, e audit.Entry) error {
	if _, err := appendServerEntry(ctx, t.srv, e); err != nil {
		return fmt.Errorf("append audit entry: %w", err)
	}

	return nil
}

// listSessionKeys returns the versions that are not retired, newest first.
func listSessionKeys(ctx context.Context, q *db.Queries) ([]session.WrappedKey, error) {
	rows, err := q.ListSessionKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("select session keys: %w", err)
	}

	out := make([]session.WrappedKey, 0, len(rows))

	for i := range rows {
		r := &rows[i]
		k := session.WrappedKey{
			CreatedAt: time.UnixMilli(r.CreatedAtMs).UTC(), SealsFrom: time.UnixMilli(r.SealsFromMs).UTC(),
			SealsUntil: time.Time{}, RetiredAt: time.Time{}, ID: r.ID, WrapperID: r.WrapperID,
			Ciphertext: r.Ciphertext,
		}

		if r.SealsUntilMs.Valid {
			k.SealsUntil = time.UnixMilli(r.SealsUntilMs.Int64).UTC()
		}

		out = append(out, k)
	}

	return out, nil
}

// AddKey implements session.KeyStore. The insert, the end of the seal of
// each version and the append of e run in one transaction.
func (s *Store) AddKey(ctx context.Context, k session.WrappedKey, e audit.Entry) error {
	// Defense in depth: sessionkeystore.Add checks k and e again in the
	// transaction. These checks stay so that the adapter refuses before it
	// opens a transaction, and they do not rely on the shared write.
	if err := k.Validate(); err != nil {
		return err
	}

	if err := sessionkeystore.ValidEntry(e); err != nil {
		return err
	}

	return runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
		return sessionkeystore.Add(ctx, sessionKeyTx{q: tx.q, srv: tx}, k, e)
	})
}

// AddFirstKey implements session.KeyStore. The transaction takes the lock of
// the scope @server first, and each statement under READ COMMITTED reads a
// new snapshot. So a call that waited for the lock lists the version of the
// call before it.
func (s *Store) AddFirstKey(ctx context.Context, k session.WrappedKey, e audit.Entry) (bool, error) {
	// Defense in depth: sessionkeystore.Add checks k and e again in the
	// transaction. These checks stay so that the adapter refuses before it
	// opens a transaction, and they do not rely on the shared write.
	if err := k.Validate(); err != nil {
		return false, err
	}

	if err := sessionkeystore.ValidEntry(e); err != nil {
		return false, err
	}

	var stored bool

	err := runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
		var addErr error

		stored, addErr = sessionkeystore.AddFirst(ctx, sessionKeyTx{q: tx.q, srv: tx}, k, e)

		return addErr
	})
	if err != nil {
		return false, err
	}

	return stored, nil
}

// ListKeys implements session.KeyStore.
func (s *Store) ListKeys(ctx context.Context) ([]session.WrappedKey, error) {
	return listSessionKeys(ctx, s.queries)
}

// RetireKeys implements session.KeyStore. The retire of each version, the
// end of the seal of each version and the append of e run in one
// transaction.
func (s *Store) RetireKeys(ctx context.Context, ids []string, at time.Time, e audit.Entry) error {
	return runServerAuditTx(ctx, s.inTx, func(tx serverAuditTx) error {
		return sessionkeystore.Retire(ctx, sessionKeyTx{q: tx.q, srv: tx}, ids, at, e)
	})
}
