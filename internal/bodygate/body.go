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

	// hold has part bytes for the body, at first most bytes, and after DeclaredTime
	// cost bytes for each byte that arrived.
	hold             *share.Hold
	part, most, cost int64
	arrived          int64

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
	// armed says that the connection has a deadline of this body.
	armed bool
	// closed says that the handler ended, so the connection is not ours.
	closed  bool
	refusal error
}

func newBody(w http.ResponseWriter, r *http.Request, hold *share.Hold, n int64) *body {
	cost := int64(1)
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Encoding")), "gzip") {
		cost = gzipExpansion
	}

	return &body{
		src: r.Body, now: time.Now, hold: hold, part: n, most: n, cost: cost, arrived: 0,
		waited: 0, fresh: 0, total: 0, finish: time.Time{}, err: nil,
		mu: sync.Mutex{}, conn: http.NewResponseController(w), armed: false, closed: false, refusal: nil,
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

	if chargeErr := b.follow(); chargeErr != nil {
		return 0, b.fail(chargeErr)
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
	b.arrived += int64(n)

	if b.fresh >= ProgressBytes {
		b.fresh, b.waited = 0, 0
	}
}

// follow makes the hold of a body that takes longer than DeclaredTime the bytes
// that arrived. The body never holds more than it got at the start.
func (b *body) follow() error {
	if b.total < DeclaredTime {
		return nil
	}

	want := b.most
	if b.arrived < b.most/b.cost {
		want = b.arrived * b.cost
	}

	var err error
	if want < b.part {
		err = b.hold.Shrink(b.part - want)
	} else {
		err = b.hold.Grow(want - b.part)
	}

	if errors.Is(err, share.ErrReleased) {
		// The rest of a refused body goes away at once and needs no memory.
		return nil
	}

	if err != nil {
		return refusal(err)
	}

	b.part = want

	return nil
}

// arm sets the read deadline of the connection. A writer with no deadline still
// gets the check of the time between two reads.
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

	b.armed = false
}

// deadline needs the lock.
func (b *body) deadline(t time.Time) error {
	if err := b.conn.SetReadDeadline(t); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return fmt.Errorf("set the deadline of the read: %w", err)
	}

	return nil
}

// shut ends the body for each later read. A read that still runs in another
// goroutine leaves no deadline on the connection.
func (b *body) shut() {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.armed {
		// The connection of a failed clear is broken, so there is nothing to do.
		_ = b.deadline(time.Time{}) == nil
	}

	b.armed, b.closed = false, true
}

// resume lets a read go on after a refusal of the memory. The body itself is good.
func (b *body) resume() {
	if errors.Is(b.err, ErrFull) || errors.Is(b.err, ErrOwnerFull) {
		b.err = nil
	}
}

func (b *body) refused() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.refusal
}

func (b *body) fail(err error) error {
	b.err = err

	if errors.Is(err, ErrSlow) || errors.Is(err, ErrFull) || errors.Is(err, ErrOwnerFull) {
		b.mu.Lock()
		defer b.mu.Unlock()

		b.refusal = err
	}

	return err
}
