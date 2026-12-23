package bodygate

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"opendustpan.org/opendustpan/internal/share"
)

const (
	// StallTime is the longest time that the server waits for the next
	// ProgressBytes of a body that holds a reservation. The Pulumi CLI tries a
	// 503 again for about 7 seconds, so a body that stops must free its part well
	// before that.
	StallTime = 3 * time.Second
	// ProgressBytes is what a body must send in each StallTime, unless it ends.
	ProgressBytes = 64 << 10
	// BodyTime is the longest time that the server waits for one body in all.
	BodyTime = 5 * time.Minute
)

// ErrSlow reports a body that did not arrive in time.
var ErrSlow = errors.New("the request body arrived too slowly")

// errFinish reports a body that is not complete at the time of FinishBy.
var errFinish = fmt.Errorf("the request body is not complete in time: %w", os.ErrDeadlineExceeded)

// Lease is the reservation of one request body. It can grow. Release frees
// everything it holds, once.
type Lease struct {
	gate *share.Gate
	hold *share.Hold
	body *body
}

// Open reserves n bytes for the body of r, for the caller with this subject. It
// returns ErrFull or ErrOwnerFull when they do not fit. All callers with no subject
// together get the part of one caller.
//
// It is the only way to get a reservation, and it replaces the body of r with one
// that must arrive in time. A read of a late body returns ErrSlow. So no client
// keeps a reservation while it sends nothing.
func (g *Gate) Open(w http.ResponseWriter, r *http.Request, subject string, n int64) (*Lease, error) {
	owner := share.Person(subject)
	if subject == "" {
		owner = share.Server("unknown caller")
	}

	hold, err := g.share.Take(owner, n)
	if err != nil {
		return nil, refusal(err)
	}

	b := &body{
		src: r.Body, conn: http.NewResponseController(w), waited: 0, total: 0, fresh: 0, finish: time.Time{}, err: nil,
		slow: atomic.Bool{},
	}
	r.Body = b

	return &Lease{gate: g.share, hold: hold, body: b}, nil
}

// refusal turns the error of the share into the one that the client gets.
func refusal(err error) error {
	if errors.Is(err, share.ErrOwnerFull) {
		return ErrOwnerFull
	}

	return ErrFull
}

// Charge acquires n more bytes on the lease, or returns ErrFull or ErrOwnerFull
// and changes nothing.
func (l *Lease) Charge(n int64) error {
	if err := l.hold.Grow(n); err != nil {
		return refusal(err)
	}

	return nil
}

// Grow is Charge for a caller that needs no reason. It reports false, and changes
// nothing, when n is negative, the lease is released, or n does not fit.
func (l *Lease) Grow(n int64) bool { return l.Charge(n) == nil }

// Release frees everything the lease holds, once. Later calls do nothing.
func (l *Lease) Release() { l.hold.Release() }

// Held reports the bytes the lease holds.
func (l *Lease) Held() int64 { return l.hold.Size() }

// Capacity reports the maximum bytes the lease can grow to: the maximum of
// its gate.
func (l *Lease) Capacity() int64 { return l.gate.Total() }

// FinishBy sets the latest time at which the body must be complete. After it a
// read returns an error that wraps os.ErrDeadlineExceeded. A second call can make
// the time earlier, and never later.
func (l *Lease) FinishBy(t time.Time) {
	if l.body.finish.IsZero() || t.Before(l.body.finish) {
		l.body.finish = t
	}
}

// Slow reports whether a read of the body returned ErrSlow. A caller that gets
// the error of a store asks here, because the store may not wrap the error of the
// reader.
func (l *Lease) Slow() bool { return l.body.slow.Load() }

// body is a request body that must arrive in time. It counts only the time in
// Read, so a slow server never makes a client late. One goroutine reads it.
type body struct {
	src  io.ReadCloser
	conn *http.ResponseController
	// waited is the time in Read since the last ProgressBytes, and fresh is the
	// bytes since then.
	waited time.Duration
	fresh  int
	// total is the time in Read since the start.
	total time.Duration
	// finish is the latest end of the body, or zero.
	finish time.Time
	// err ends each later read. slow is separate, because a store can still read
	// the body in another goroutine when the handler asks.
	err  error
	slow atomic.Bool
}

func (b *body) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}

	start := time.Now()

	left, late := b.left(start)
	if left <= 0 {
		return 0, b.fail(late)
	}

	if err := b.deadline(start.Add(left)); err != nil {
		return 0, b.fail(err)
	}

	n, err := b.src.Read(p)
	b.count(n, time.Since(start))

	if errors.Is(err, os.ErrDeadlineExceeded) {
		return n, b.fail(late)
	}

	// A deadline that stays would end the request while the server works. Over
	// HTTP/2 it would also end the body.
	if clearErr := b.deadline(time.Time{}); clearErr != nil {
		return n, b.fail(clearErr)
	}

	if err != nil {
		// A reader needs the plain io.EOF.
		return n, b.fail(err)
	}

	return n, nil
}

func (b *body) Close() error {
	if err := b.src.Close(); err != nil {
		return fmt.Errorf("close the request body: %w", err)
	}

	return nil
}

// left returns the time that the next read may take, and the error of a read that
// takes longer.
func (b *body) left(now time.Time) (time.Duration, error) {
	left := min(StallTime-b.waited, BodyTime-b.total)
	if finish := b.finish.Sub(now); !b.finish.IsZero() && finish < left {
		return finish, errFinish
	}

	return left, ErrSlow
}

func (b *body) count(n int, d time.Duration) {
	b.waited += d
	b.total += d
	b.fresh += n

	if b.fresh >= ProgressBytes {
		b.fresh, b.waited = 0, 0
	}
}

// deadline sets the read deadline of the connection. A writer with no deadline
// still gets the check of the time between two reads.
func (b *body) deadline(t time.Time) error {
	if err := b.conn.SetReadDeadline(t); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return fmt.Errorf("set the deadline of the read: %w", err)
	}

	return nil
}

func (b *body) fail(err error) error {
	b.err = err
	b.slow.Store(errors.Is(err, ErrSlow))

	return err
}
