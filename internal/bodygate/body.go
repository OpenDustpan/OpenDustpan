package bodygate

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"opendustpan.org/opendustpan/internal/share"
)

// errFinish reports a body that is not complete at the time of FinishIn.
var errFinish = fmt.Errorf("the request body is not complete in time: %w", os.ErrDeadlineExceeded)

// body is a request body that must arrive in time. It counts only the time in
// Read, so a slow server never makes a client late. One goroutine reads it.
type body struct {
	src io.ReadCloser
	now func() time.Time

	// hold has part bytes for the body: cost bytes for each byte that arrived, at most
	// the bytes that the request asked for, or the used bytes when they are more.
	hold             *share.Hold
	part, most, cost int64
	arrived, used    int64
	// capacity is the size of the whole gate.
	capacity int64

	// waited is the time in Read since the last ProgressBytes, and fresh is the
	// bytes since then.
	waited time.Duration
	fresh  int
	// total is the time in Read since the start.
	total time.Duration
	// finish is the latest end of the body, or zero.
	finish time.Time
	// err ends each later read.
	err error

	// mu guards the fields below. A store can still read the body in another
	// goroutine when the handler ends.
	mu   sync.Mutex
	conn *http.ResponseController
	// served says that a real server has the connection.
	served bool
	// armed says that the connection has a deadline of this body.
	armed bool
	// closed says that the handler ended, so the connection is not ours.
	closed bool
	// done says that nothing of the body is left, or that its time is up.
	done    bool
	refusal error
}

func newBody(w http.ResponseWriter, r *http.Request, hold *share.Hold, n, capacity int64) *body {
	cost := int64(1)
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Encoding")), "gzip") {
		cost = gzipExpansion
	}

	return &body{
		src:     r.Body,
		now:     time.Now,
		hold:    hold,
		part:    0,
		most:    n,
		cost:    cost,
		arrived: 0, used: 0,
		capacity: capacity,
		waited:   0,
		fresh:    0,
		total:    0,
		finish:   time.Time{},
		err:      nil,
		mu:       sync.Mutex{},
		conn:     http.NewResponseController(w),
		served:   served(r),
		armed:    false,
		closed:   false,
		done:     r.Body == nil || r.Body == http.NoBody,
		refusal:  nil,
	}
}

func (b *body) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}

	start := b.now()

	left, late := b.left(start)
	if left <= 0 {
		return 0, b.fail(late)
	}

	if err := b.arm(start.Add(left)); err != nil {
		return 0, b.fail(err)
	}

	n, err := b.src.Read(p)
	// Defense in depth: a refusal of the caller after the body never matches io.EOF.
	// The exact comparison stays so that no error that wraps io.EOF ends the body.
	ended := err == io.EOF
	b.count(n, b.now().Sub(start))

	if errors.Is(err, os.ErrDeadlineExceeded) {
		b.expire()

		return n, b.fail(late)
	}

	// A deadline that stays would end the request while the server works. Over
	// HTTP/2 it would also end the body.
	if clearErr := b.disarm(); clearErr != nil {
		return n, b.fail(clearErr)
	}

	// The rest of a refused body goes away at once and needs no memory.
	if fitErr := b.fit(); fitErr != nil && !errors.Is(fitErr, share.ErrReleased) {
		return 0, b.fail(b.refusalOf(fitErr))
	}

	if ended {
		// A reader needs the plain io.EOF.
		return n, b.complete()
	}

	if err != nil {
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
	b.arrived += int64(n)

	if b.fresh >= ProgressBytes {
		b.fresh, b.waited = 0, 0
	}
}

// fit makes the hold of the body the larger of two sizes: what arrived, at most what
// the request asked for at the start, and what the server uses for it.
func (b *body) fit() error {
	want := b.want()
	if want <= b.part {
		return nil
	}

	if err := b.hold.Grow(want - b.part); err != nil {
		return fmt.Errorf("reserve memory for the body: %w", err)
	}

	b.part = want

	return nil
}

// want returns the bytes that the body needs now.
func (b *body) want() int64 {
	size := b.most
	if b.arrived < b.most/b.cost {
		size = b.arrived * b.cost
	}

	return max(size, b.used)
}

// refusalOf turns the error of fit into the one that the client gets.
func (b *body) refusalOf(err error) error {
	if b.hold.Size()-b.part+b.want() > b.capacity {
		return ErrNeverFits
	}

	return refusal(err)
}

// served reports whether a real server handles r. A test can call a handler with no
// connection.
func served(r *http.Request) bool {
	_, ok := r.Context().Value(http.ServerContextKey).(*http.Server)

	return ok
}

// arm sets the read deadline of the connection.
func (b *body) arm(t time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return http.ErrBodyReadAfterClose
	}

	b.armed = true

	return b.deadline(t)
}

// disarm removes the deadline that arm set.
func (b *body) disarm() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.armed {
		return nil
	}

	b.armed = false

	return b.deadline(time.Time{})
}

// expire keeps the deadline that ended a read, so that the server does not wait for
// the rest of the body after the handler.
func (b *body) expire() {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.armed, b.done = false, true
}

// deadline needs the lock. A writer of a real server that hides the deadline is an
// error: without it a client that stops would hold the request open for ever.
func (b *body) deadline(t time.Time) error {
	if err := b.conn.SetReadDeadline(t); err != nil && (b.served || !errors.Is(err, http.ErrNotSupported)) {
		return fmt.Errorf("set the deadline of the read: %w", err)
	}

	return nil
}

// shut ends the body for each later read. The HTTP server reads the rest of a body
// after the handler and has no time limit for it, so an unread rest gets a deadline.
// The HTTP server removes it before the next request of the connection.
func (b *body) shut() {
	b.mu.Lock()
	defer b.mu.Unlock()

	if !b.closed && !b.done {
		// The connection of a failed call is broken, so there is nothing to do.
		_ = b.deadline(b.now().Add(discardTime)) == nil
	}

	b.armed, b.closed = false, true
}

// resume lets a read go on after a refusal of the memory. The body itself is good.
func (b *body) resume() {
	if noMemory(b.err) {
		b.err = nil
	}
}

// noMemory reports whether err refuses a body that is good in itself.
func noMemory(err error) bool {
	return errors.Is(err, ErrFull) || errors.Is(err, ErrOwnerFull) || errors.Is(err, ErrNeverFits)
}

func (b *body) refused() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.refusal
}

// complete marks the body as read to its end, and returns io.EOF.
func (b *body) complete() error {
	b.err = io.EOF

	b.mu.Lock()
	defer b.mu.Unlock()

	b.done = true

	return io.EOF
}

func (b *body) fail(err error) error {
	b.err = err

	if errors.Is(err, ErrSlow) || noMemory(err) {
		b.mu.Lock()
		defer b.mu.Unlock()

		b.refusal = err
	}

	return err
}
