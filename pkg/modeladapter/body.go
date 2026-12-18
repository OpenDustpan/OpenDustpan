package modeladapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/internal/agent"
)

// ErrBodyTooLarge reports an answer above MaxBodyBytes.
var ErrBodyTooLarge = errors.New("the answer is larger than the limit")

// ErrIdle reports a stream with no byte for the idle timeout.
var ErrIdle = errors.New("the stream sent no byte for too long")

// limitedBody reads at most MaxBodyBytes, fails when no byte arrives for the
// idle timeout, and cancels the call when it closes.
type limitedBody struct {
	r         io.ReadCloser
	cancel    context.CancelFunc
	timer     *time.Timer
	left      int64
	idle      atomic.Bool
	idleAfter time.Duration
	last      error
}

func newLimitedBody(r io.ReadCloser, cancel context.CancelFunc, idle time.Duration) *limitedBody {
	b := &limitedBody{
		r: r, cancel: cancel, timer: nil, left: MaxBodyBytes + 1, idle: atomic.Bool{}, idleAfter: idle, last: nil,
	}

	b.timer = time.AfterFunc(idle, func() {
		b.idle.Store(true)
		b.cancel()
	})

	return b
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, ErrBodyTooLarge
	}

	if int64(len(p)) > b.left {
		p = p[:b.left]
	}

	n, readErr := b.r.Read(p)
	b.left -= int64(n)
	b.timer.Reset(b.idleAfter)

	if b.left <= 0 {
		return n, ErrBodyTooLarge
	}

	if readErr != nil && b.idle.Load() {
		return n, ErrIdle
	}

	// The caller of Read tests for io.EOF itself, so the error passes as it is.
	b.last = readErr

	return n, b.last
}

func (b *limitedBody) Close() error {
	b.timer.Stop()
	b.cancel()

	if err := b.r.Close(); err != nil {
		return fmt.Errorf("close the answer body: %w", err)
	}

	return nil
}

// ReadAll reads the whole reply body and closes it. It maps a read error to
// the sentinel of the port.
func ReadAll(ctx context.Context, r io.ReadCloser) ([]byte, error) {
	defer Discard(r)

	data, err := io.ReadAll(r)
	if err != nil {
		return nil, ReadError(ctx, err)
	}

	return data, nil
}

// ReadError maps an error of the read of a reply body to a sentinel.
func ReadError(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("model call ended: %w", ctx.Err())
	case errors.Is(err, ErrBodyTooLarge):
		return fmt.Errorf("%w: the answer is larger than %d bytes", agent.ErrModelRequest, MaxBodyBytes)
	default:
		return fmt.Errorf("%w: the answer broke", agent.ErrModelUnavailable)
	}
}
