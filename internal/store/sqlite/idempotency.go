package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"opendustpan.org/opendustpan/internal/store/codec"
	"opendustpan.org/opendustpan/internal/store/sqlite/internal/db"
	"opendustpan.org/opendustpan/pkg/idempotency"
	"opendustpan.org/opendustpan/pkg/secret"
)

var _ idempotency.Store = (*Idempotency)(nil)

// Idempotency is the store of replay records on the database of a Store. It
// implements idempotency.Store.
//
// The server key of the fingerprints is a random key that the key-encryption
// key seals in the database. A process keeps the key it unwrapped, and uses it only while the
// database row has the same sealed bytes. When
// the key-encryption key cannot open the sealed key (the operator lost it or
// changed it), the next Begin replaces the sealed key and deletes every
// record in one transaction: a retry then does its operation again, and no
// request fails. The wrapper must not be nil.
type Idempotency struct {
	store *Store
	keys  *codec.IdempotencyKeys
}

// Idempotency returns the store of replay records on s. wrapper seals the
// server key of the fingerprints.
func (s *Store) Idempotency(wrapper secret.Wrapper) *Idempotency {
	return &Idempotency{store: s, keys: codec.NewIdempotencyKeys(wrapper)}
}

// idempotencyKeyOps returns the operations of the key row in the transaction
// of q. The write transaction of the database holds the row exclusively.
func idempotencyKeyOps(q *db.Queries) codec.IdempotencyKeyOps {
	return codec.IdempotencyKeyOps{
		Exclusive: true,
		Get: func(ctx context.Context) (codec.IdempotencyKeyRow, bool, error) {
			var none codec.IdempotencyKeyRow

			row, err := q.GetIdempotencyServerKey(ctx)
			if errors.Is(err, sql.ErrNoRows) {
				return none, false, nil
			}

			if err != nil {
				return none, false, fmt.Errorf("select idempotency server key: %w", err)
			}

			return codec.IdempotencyKeyRow{WrappedKey: row.WrappedKey, WrapperID: row.WrapperID}, true, nil
		},
		Insert: func(ctx context.Context, row codec.IdempotencyKeyRow) error {
			err := q.InsertIdempotencyServerKey(ctx, db.InsertIdempotencyServerKeyParams{
				WrappedKey: row.WrappedKey, WrapperID: row.WrapperID,
			})
			if err != nil {
				return fmt.Errorf("insert idempotency server key: %w", err)
			}

			return nil
		},
		Replace: func(ctx context.Context, old []byte, row codec.IdempotencyKeyRow) (bool, error) {
			n, err := q.ReplaceIdempotencyServerKey(ctx, db.ReplaceIdempotencyServerKeyParams{
				NewWrappedKey: row.WrappedKey, NewWrapperID: row.WrapperID, OldWrappedKey: old,
			})
			if err != nil {
				return false, fmt.Errorf("replace idempotency server key: %w", err)
			}

			return n == 1, nil
		},
		DeleteRecords: func(ctx context.Context) error {
			if err := q.DeleteAllIdempotencyRecords(ctx); err != nil {
				return fmt.Errorf("delete idempotency records: %w", err)
			}

			return nil
		},
	}
}

// Begin implements idempotency.Store. A Reducing request writes its record on
// the control path, so maintenance mode does not refuse the record of a route
// that ends access.
func (i *Idempotency) Begin(
	ctx context.Context, ref idempotency.Ref, material []byte, now time.Time, opts ...idempotency.BeginOption,
) (idempotency.Result, error) {
	if err := ref.Validate(); err != nil {
		return idempotency.Result{}, err
	}

	token, err := codec.NewIdempotencyToken()
	if err != nil {
		return idempotency.Result{}, err
	}

	i.store.mu.RLock()
	defer i.store.mu.RUnlock()

	var res idempotency.Result

	var resolved codec.IdempotencyKey

	// Defense in depth: the route decides Reducing. The routes of
	// reducingroute.Routes pass the runner maintenance gate
	// (withRunnerMaintenance in pkg/dustpan), and the installation API has no
	// maintenance gate. This store does not check the route. The HTTP
	// middleware (HandleReducing in internal/api/idempotent) refuses Reducing
	// for a route that is not on the list, so a route outside the list cannot
	// write its record in maintenance mode.
	run := i.store.inTx
	if slices.Contains(opts, idempotency.Reducing) {
		run = i.store.inControlTx
	}

	err = run(ctx, func(q *db.Queries) error {
		var keyErr error

		if resolved, keyErr = i.keys.Resolve(ctx, idempotencyKeyOps(q)); keyErr != nil {
			return keyErr
		}

		var txErr error

		res, txErr = startOrFind(ctx, q, codec.IdempotencyAttempt{
			Ref: ref, Fingerprint: idempotency.Fingerprint(resolved.Key, material), Token: token, Now: now,
		})

		return txErr
	})
	if err != nil {
		return idempotency.Result{}, err
	}

	i.keys.Remember(resolved)

	return res, nil
}

// startOrFind deletes the record of ref when it expired, then writes a
// pending record with token, or finds the record that holds the name.
func startOrFind(ctx context.Context, q *db.Queries, at codec.IdempotencyAttempt) (idempotency.Result, error) {
	ref, fp, token := at.Ref, at.Fingerprint, at.Token
	override := codec.IdempotencyOverrideMillis(at.Now)

	expired := db.DeleteExpiredIdempotencyRecordParams{
		Principal: ref.Principal, Method: ref.Method, Path: ref.Path, IdemKey: string(ref.Key),
		NowOverrideMs: override, RecordTtlMs: idempotency.RecordTTL.Milliseconds(),
		PendingTtlMs: idempotency.PendingTTL.Milliseconds(),
	}

	if err := q.DeleteExpiredIdempotencyRecord(ctx, expired); err != nil {
		return idempotency.Result{}, fmt.Errorf("delete expired idempotency record: %w", err)
	}

	n, err := q.InsertIdempotencyRecord(ctx, db.InsertIdempotencyRecordParams{
		Principal: ref.Principal, Method: ref.Method, Path: ref.Path, IdemKey: string(ref.Key),
		Fingerprint: fp, Token: token, NowOverrideMs: override,
	})
	if err != nil {
		return idempotency.Result{}, fmt.Errorf("insert idempotency record: %w", err)
	}

	if n == 1 {
		started := codec.IdempotencyOutcome(idempotency.Started)
		started.Token = token

		return started, nil
	}

	row, err := q.GetIdempotencyRecord(ctx, db.GetIdempotencyRecordParams{
		Principal: ref.Principal, Method: ref.Method, Path: ref.Path, IdemKey: string(ref.Key),
	})
	if err != nil {
		return idempotency.Result{}, fmt.Errorf("select idempotency record: %w", err)
	}

	if len(fp) == 0 {
		return codec.StreamConflict(codec.IdempotencyRow(row))
	}

	return codec.ClassifyIdempotency(codec.IdempotencyRow(row), fp)
}

// completeIdempotencyRecord stores a on the pending record that holds token,
// in the transaction of q. It returns idempotency.ErrLost when none holds it.
func completeIdempotencyRecord(
	ctx context.Context, q *db.Queries, ref idempotency.Ref, token string, a idempotency.Answer,
) error {
	if err := a.Validate(); err != nil {
		return err
	}

	headers, err := codec.EncodeIdempotencyHeaders(a.Headers)
	if err != nil {
		return err
	}

	body := a.Body
	if body == nil {
		body = []byte{}
	}

	n, err := q.CompleteIdempotencyRecord(ctx, db.CompleteIdempotencyRecordParams{
		Status: int64(a.Status), Headers: headers, Body: body,
		Principal: ref.Principal, Method: ref.Method, Path: ref.Path, IdemKey: string(ref.Key), Token: token,
	})
	if err != nil {
		return fmt.Errorf("update idempotency record: %w", err)
	}

	if n == 0 {
		return idempotency.ErrLost
	}

	return nil
}

// Complete implements idempotency.Store.
func (i *Idempotency) Complete(ctx context.Context, ref idempotency.Ref, token string, a idempotency.Answer) error {
	if err := ref.Validate(); err != nil {
		return err
	}

	if err := a.Validate(); err != nil {
		return err
	}

	i.store.mu.RLock()
	defer i.store.mu.RUnlock()

	return i.store.inTx(ctx, func(q *db.Queries) error {
		return completeIdempotencyRecord(ctx, q, ref, token, a)
	})
}

// Abandon implements idempotency.Store.
func (i *Idempotency) Abandon(ctx context.Context, ref idempotency.Ref, token string) error {
	if err := ref.Validate(); err != nil {
		return err
	}

	i.store.mu.RLock()
	defer i.store.mu.RUnlock()

	// Abandon frees a key and writes no domain data, so it runs on the control
	// path in every mode. A reducing route that fails must free its key in
	// maintenance mode too.
	err := i.store.inControlTx(ctx, func(q *db.Queries) error {
		return q.AbandonIdempotencyRecord(ctx, db.AbandonIdempotencyRecordParams{
			Principal: ref.Principal, Method: ref.Method, Path: ref.Path, IdemKey: string(ref.Key), Token: token,
		})
	})
	if err != nil {
		return fmt.Errorf("delete idempotency record: %w", err)
	}

	return nil
}

// Sweep implements idempotency.Store.
func (i *Idempotency) Sweep(ctx context.Context, now time.Time) (int, error) {
	i.store.mu.RLock()
	defer i.store.mu.RUnlock()

	var n int64

	err := i.store.inTx(ctx, func(q *db.Queries) error {
		var err error

		n, err = q.SweepIdempotencyRecords(ctx, db.SweepIdempotencyRecordsParams{
			NowOverrideMs: codec.IdempotencyOverrideMillis(now), RecordTtlMs: idempotency.RecordTTL.Milliseconds(),
			PendingTtlMs: idempotency.PendingTTL.Milliseconds(),
		})

		return err
	})
	if err != nil {
		return 0, fmt.Errorf("sweep idempotency records: %w", err)
	}

	return int(n), nil
}

// finishCompletion stores the answer of the Completion that ctx carries, in
// the transaction of q, for the result of the write. A context with no
// Completion changes nothing. It returns idempotency.ErrLost when the pending
// record of the request is not in place, and the write then rolls back.
func finishCompletion(ctx context.Context, q *db.Queries, result any) error {
	c, ok := idempotency.CompletionFrom(ctx)
	if !ok {
		return nil
	}

	return c.Finish(result, func(token string, a idempotency.Answer) error {
		return completeIdempotencyRecord(ctx, q, c.Ref, token, a)
	})
}

// BeginStream reserves and fingerprints a stream on the normal write path.
func (i *Idempotency) BeginStream(
	ctx context.Context,
	r idempotency.Ref,
	in codec.Stream,
) (idempotency.Result, error) {
	ops := codec.StreamOps[*db.Queries]{
		Run: i.streamTx, Keys: i.keys, KeyOps: idempotencyKeyOps, Exclusive: idempotencyKeyOps,
		Reserve: startOrFind, Attach: attachFingerprint, Lookup: liveFingerprint, Abandon: i.Abandon,
	}
	return ops.BeginStream(ctx, r, in)
}

// streamTx runs one short transaction of a stream under the shared lock of
// the restore swap. The lock does not cover the read of the body, because a
// slow client must not block a restore.
func (i *Idempotency) streamTx(ctx context.Context, fn func(*db.Queries) error) error {
	i.store.mu.RLock()
	defer i.store.mu.RUnlock()

	return i.store.inTx(ctx, fn)
}

func attachFingerprint(ctx context.Context, q *db.Queries, at codec.IdempotencyAttempt) error {
	r := at.Ref
	// Defense in depth: the random token names one reservation. The update
	// checks the scope too and does not rely on the token alone.
	n, err := q.AttachIdempotencyFingerprint(ctx, db.AttachIdempotencyFingerprintParams{
		Principal:     r.Principal,
		Method:        r.Method,
		Path:          r.Path,
		IdemKey:       string(r.Key),
		Token:         at.Token,
		Fingerprint:   at.Fingerprint,
		NowOverrideMs: codec.IdempotencyOverrideMillis(at.Now),
		TtlMs:         idempotency.PendingTTL.Milliseconds(),
	})
	if err != nil {
		return fmt.Errorf("attach idempotency fingerprint: %w", err)
	}
	if n != 1 {
		return idempotency.ErrLost
	}
	return nil
}

func liveFingerprint(ctx context.Context, q *db.Queries, at codec.IdempotencyAttempt) ([]byte, error) {
	r := at.Ref
	// Defense in depth: the random token names one record. The query checks the
	// scope too and does not rely on the token alone.
	fp, err := q.GetLiveIdempotencyFingerprint(ctx, db.GetLiveIdempotencyFingerprintParams{
		Principal: r.Principal, Method: r.Method, Path: r.Path, IdemKey: string(r.Key), Token: at.Token,
		NowOverrideMs: codec.IdempotencyOverrideMillis(at.Now), TtlMs: idempotency.RecordTTL.Milliseconds(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, idempotency.ErrLost
	}
	if err != nil {
		return nil, fmt.Errorf("read idempotency fingerprint: %w", err)
	}
	return fp, nil
}
