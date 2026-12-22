package idempotency

import (
	"context"
	"errors"
	"io"
	"time"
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

// StreamStore reserves a key before reading Body. InProgress reads nothing.
// Started returns a token only after attaching the full HMAC to a live
// reservation. The caller must complete it in the publication transaction
// or abandon it. Replayed means only that the bytes match. No answer is
// returned. Recheck access and the target before looking up any answer.
// A failed read leaves the reservation to expire. ErrLost reports loss of
// the record or server key during the read.
type StreamStore interface {
	BeginStream(ctx context.Context, ref Ref, in Stream) (Result, error)
}
