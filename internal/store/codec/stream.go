package codec

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"time"

	"opendustpan.org/opendustpan/pkg/idempotency"
)

// ErrStreamLimit reports a body longer than the allowed number of bytes.
var ErrStreamLimit = errors.New("idempotency body exceeds limit")

// ErrStreamRead hides reader errors that can include request bytes.
var ErrStreamRead = errors.New("cannot read idempotency body")

// Stream holds the raw request and its byte limit. Now is for tests only.
// Leave it nil to use the database clock for both transactions.
type Stream struct {
	Body  io.Reader
	Limit int64
	Now   func() time.Time
}

// Two 256 MiB parts and the 80-byte header of an uploaded plan.
const maxStreamBytes = 536_870_992

// StreamOps shares the two short transactions across the SQL dialects.
type StreamOps[Q any] struct {
	Run       func(context.Context, func(Q) error) error
	Keys      *IdempotencyKeys
	KeyOps    func(Q) IdempotencyKeyOps
	Exclusive func(Q) IdempotencyKeyOps
	Reserve   func(context.Context, Q, IdempotencyAttempt) (idempotency.Result, error)
	Attach    func(context.Context, Q, IdempotencyAttempt) error
	Lookup    func(context.Context, Q, IdempotencyAttempt) ([]byte, error)
}

// StreamConflict classifies a collision before any body read. Keep the
// completed row's identity private until the second transaction checks it.
func StreamConflict(row IdempotencyRow) (idempotency.Result, error) {
	if row.Status == 0 {
		return IdempotencyOutcome(idempotency.InProgress), nil
	}
	if row.Token == "" || len(row.Fingerprint) != sha256.Size || !idempotency.Storable(int(row.Status)) {
		return idempotency.Result{}, idempotency.ErrInvalid
	}
	result := IdempotencyOutcome(idempotency.Replayed)
	result.Token = row.Token
	return result, nil
}

func streamTime(in Stream) time.Time {
	if in.Now != nil {
		return in.Now()
	}
	return time.Time{}
}

// BeginStream reserves a key before reading Body. InProgress reads nothing.
// Started returns a token only after attaching the full HMAC to a live
// reservation. The caller must complete it in the publication transaction
// or abandon it. Replayed means only that the bytes match. No answer is
// returned. Recheck access and the target before looking up any answer.
// A failed read leaves the reservation to expire. idempotency.ErrLost reports loss of
// the record or server key during the read.
// It never hands the key, a partial fingerprint or a saved answer
// to the consumer. An empty blob cannot be a SHA-256 HMAC.
func (ops StreamOps[Q]) BeginStream(
	ctx context.Context,
	r idempotency.Ref,
	in Stream,
) (idempotency.Result, error) {
	if err := r.Validate(); err != nil {
		return idempotency.Result{}, err
	}
	if in.Body == nil || in.Limit <= 0 || in.Limit > maxStreamBytes {
		return idempotency.Result{}, idempotency.ErrInvalid
	}
	token, err := NewIdempotencyToken()
	if err != nil {
		return idempotency.Result{}, err
	}
	at := IdempotencyAttempt{Ref: r, Token: token, Fingerprint: []byte{}, Now: streamTime(in)}
	res, key, err := ops.reserve(ctx, at, ops.KeyOps)
	if errors.Is(err, ErrIdempotencyResetNeeded) {
		res, key, err = ops.reserve(ctx, at, ops.Exclusive)
	}
	if err != nil {
		return idempotency.Result{}, err
	}
	ops.Keys.Remember(key)
	if res.Outcome == idempotency.InProgress {
		return res, nil
	}
	mac := hmac.New(sha256.New, key.Key)
	n, err := io.Copy(mac, io.LimitReader(in.Body, in.Limit+1))
	if n > in.Limit {
		return idempotency.Result{}, ErrStreamLimit
	}
	if err != nil {
		return idempotency.Result{}, ErrStreamRead
	}
	at.Fingerprint = mac.Sum(nil)
	at.Now = streamTime(in)
	at.Token = res.Token
	return ops.finish(ctx, at, key.Wrapped, res.Outcome)
}

func (ops StreamOps[Q]) reserve(
	ctx context.Context,
	at IdempotencyAttempt,
	keys func(Q) IdempotencyKeyOps,
) (idempotency.Result, IdempotencyKey, error) {
	var key IdempotencyKey
	var res idempotency.Result
	err := ops.Run(ctx, func(q Q) error {
		var err error
		key, err = ops.Keys.Resolve(ctx, keys(q))
		if err != nil {
			return err
		}
		res, err = ops.Reserve(ctx, q, at)
		return err
	})
	return res, key, err
}

func (ops StreamOps[Q]) finish(
	ctx context.Context,
	at IdempotencyAttempt,
	wrapped []byte,
	outcome idempotency.Outcome,
) (idempotency.Result, error) {
	res := IdempotencyOutcome(outcome)
	err := ops.Run(ctx, func(q Q) error {
		row, found, err := ops.KeyOps(q).Get(ctx)
		if err != nil {
			return err
		}
		if !found || !bytes.Equal(row.WrappedKey, wrapped) {
			return idempotency.ErrLost
		}
		if outcome == idempotency.Started {
			res.Token = at.Token
			return ops.Attach(ctx, q, at)
		}
		saved, err := ops.Lookup(ctx, q, at)
		if err != nil {
			return err
		}
		if !hmac.Equal(saved, at.Fingerprint) {
			res.Outcome = idempotency.Reused
		}
		return nil
	})
	if err != nil {
		return idempotency.Result{}, fmt.Errorf("check streaming reservation: %w", err)
	}
	return res, nil
}
