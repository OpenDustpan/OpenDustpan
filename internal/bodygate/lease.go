package bodygate

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/share"
)

const (
	// StallTime is the longest time that the server waits for the client to send, or
	// to take, the next ProgressBytes of a request that holds a reservation. The
	// Pulumi CLI tries a 503 again for about 7 seconds, so a client that stops must
	// free its part well before that.
	StallTime = 3 * time.Second
	// ProgressBytes is what a client must send or take in each StallTime.
	ProgressBytes = 64 << 10
	// BodyTime is the longest time that the server waits for one body in all, and
	// for the client to take one answer in all.
	BodyTime = 5 * time.Minute
	// discardTime is how long the server reads the rest of a refused body.
	discardTime = 10 * time.Second
)

// ErrSlow reports a body that did not arrive in time.
var ErrSlow = errors.New("the request body arrived too slowly")

// Lease is the reservation of one request body. It can grow. Release frees
// everything it holds, once.
type Lease struct {
	gate *share.Gate
	hold *share.Hold
	body *body
}

// Open starts the reservation of the body of r, for the caller with this subject. n
// is the most that the body reserves. Open returns ErrFull or ErrOwnerFull when n
// bytes do not fit now. All callers with no subject together get the part of one
// caller.
//
// The reservation has only the bytes that arrived, and it grows with each read. So a
// request that declares a large body and sends nothing takes nothing from others. A
// read that does not fit returns ErrFull or ErrOwnerFull.
//
// It is the only way to get a reservation, and it replaces the body of r with one
// that must arrive in time. A read of a late body returns ErrSlow.
func (g *Gate) Open(w http.ResponseWriter, r *http.Request, subject string, n int64) (*Lease, error) {
	owner := share.Person(subject)
	if subject == "" {
		owner = share.Server("unknown caller")
	}

	if err := g.share.Room(owner, n); err != nil {
		return nil, refusal(err)
	}

	hold, err := g.share.Take(owner, 0)
	if err != nil {
		return nil, refusal(err)
	}

	b := newBody(w, r, hold, n, g.Max())
	b.now = g.now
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

// Cover makes the reservation of the body at least n bytes, for a server that uses
// more memory for the body than its size. It adds nothing to a body whose arrived bytes
// already reserve n. It returns ErrFull, ErrOwnerFull or ErrNeverFits and changes
// nothing when the bytes do not fit. Only the goroutine that reads the body calls it.
func (l *Lease) Cover(n int64) error {
	l.body.used = max(l.body.used, n)

	if err := l.body.fit(); err != nil {
		return l.body.refusalOf(err)
	}

	return nil
}

// Grow is Charge for a caller that needs no reason. It reports false, and changes
// nothing, when n is negative, the lease is released, or n does not fit.
func (l *Lease) Grow(n int64) bool { return l.Charge(n) == nil }

// Release frees everything the lease holds and ends the body, once. Later calls do
// nothing. A read after it gives an error and does not touch the connection, which
// can already serve another request. An unread rest of the body must arrive in a short
// time.
func (l *Lease) Release() {
	l.hold.Release()
	l.body.shut()
}

// Discard frees everything the lease holds and reads the rest of a refused body, at
// most limit bytes and for a short time. A client that still sends when the answer
// comes can get a reset connection and not the answer. It returns the error of the
// read, which changes nothing for the caller. Call Refusal before it, because the
// rest of the body can be slow too.
func (l *Lease) Discard(limit int64) error {
	l.hold.Release()
	l.FinishIn(discardTime)
	l.body.resume()

	if _, err := io.Copy(io.Discard, io.LimitReader(l.body, limit)); err != nil {
		return fmt.Errorf("read the rest of the body: %w", err)
	}

	return nil
}

// Held reports the bytes the lease holds.
func (l *Lease) Held() int64 { return l.hold.Size() }

// Capacity reports the maximum bytes the lease can grow to: the maximum of
// its gate.
func (l *Lease) Capacity() int64 { return l.gate.Total() }

// FinishIn sets the time from now in which the body must be complete. After it a
// read returns an error that wraps os.ErrDeadlineExceeded. A second call can make
// the end earlier, and never later.
func (l *Lease) FinishIn(d time.Duration) {
	t := l.body.now().Add(d)
	if l.body.finish.IsZero() || t.Before(l.body.finish) {
		l.body.finish = t
	}
}

// Refusal returns ErrSlow, ErrFull, ErrOwnerFull or ErrNeverFits when a read of the
// body ended with it, else nil. A caller that gets the error of a store asks here, because the
// store may not wrap the error of the reader.
func (l *Lease) Refusal() error { return l.body.refused() }
