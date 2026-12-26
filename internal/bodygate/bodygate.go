// Package bodygate bounds concurrent large request bodies by bytes in
// flight. A large body reserves its share before the server reads it and
// releases it when served. A body that does not fit answers 503, so a burst
// of large requests waits instead of exhausting memory.
package bodygate

import (
	"crypto/rand"
	"errors"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"opendustpan.org/opendustpan/internal/share"
)

const (
	// DefaultMaxInFlight bounds concurrent large bodies by bytes held at
	// once unless configured otherwise.
	DefaultMaxInFlight = 128 << 20
	// RetryAfterSeconds is the Retry-After delay answered with a 503 when
	// the gate is full.
	RetryAfterSeconds = "1"
	// StreamCost is what a body that streams reserves: the fixed cost of
	// its buffers, not its limit (ADR 45, decision 2). It comes from a
	// measurement (pkg/workspace/upload_memory_test.go): a 30 MiB OpenTofu
	// state with thousands of resources, or one with a single 24 MiB string,
	// holds at most 4.4 MiB at once through the TFE upload and the http
	// backend write, sealed or not, and 3.7 MiB under the race detector.
	// The cost is twice that peak. StreamCost covers the buffers of a body
	// that streams; an outputs document, which the server holds whole, is
	// charged to the same lease as it grows (a Lease), so it does not rely
	// on this cost. Sealing buffers the outputs again (a 7.9 MiB document
	// peaks at 14.1 MiB unsealed and 27.6 MiB sealed).
	StreamCost = 8 << 20
)

// retryAfterJitterBound bounds the random Retry-After delay: values 1 to 3.
const retryAfterJitterBound = 3

// retryAfterJitterBase is the lowest random Retry-After delay in seconds.
const retryAfterJitterBase = 1

// gzipExpansion is the size factor a gzip body reserves over its wire
// length: JSON checkpoints and secrets compress well, and the decoder holds
// the decompressed form.
const gzipExpansion = 8

// ownerParts is the part of the gate that one owner gets: one half.
const ownerParts = 2

// Errors of a request that gets no reservation. The first two end when other requests
// end.
var (
	// ErrFull reports that the free part of the gate is not enough.
	ErrFull = errors.New("server is busy")
	// ErrOwnerFull reports that the caller holds its part of the gate.
	ErrOwnerFull = errors.New("you have too many large requests at the same time")
	// ErrNeverFits reports a body that needs more than the whole gate. Another try
	// cannot succeed.
	ErrNeverFits = errors.New("the body needs more memory than --max-body-bytes-in-flight allows")
)

// Gate bounds concurrent large bodies by bytes in flight. A large body
// reserves its share before it is read and releases it when served. A body
// that does not fit answers 503, so a burst of large requests waits instead
// of exhausting memory. One caller gets at most one half of the gate, but its
// only body may be larger.
type Gate struct {
	share *share.Gate
	now   func() time.Time
}

// New returns a gate with capacity n. Zero or less means DefaultMaxInFlight.
func New(n int64) *Gate { return NewWithClock(n, time.Now) }

// NewWithClock is New with the clock that measures the time of each client.
func NewWithClock(n int64, now func() time.Time) *Gate {
	if n <= 0 {
		n = DefaultMaxInFlight
	}

	return &Gate{share: share.New(n, n/ownerParts), now: now}
}

// InFlight reports the bytes currently reserved, for tests and metrics.
func (g *Gate) InFlight() int64 { return g.share.Used() }

// Max reports the capacity of the gate in bytes. A nil gate reports zero.
func (g *Gate) Max() int64 {
	if g == nil {
		return 0
	}

	return g.share.Total()
}

// OwnerMax reports the bytes that one caller gets for more than one body.
func (g *Gate) OwnerMax() int64 { return g.share.Each() }

// Reservation returns the bytes one body reserves: its declared length when
// the request carries one (times gzipExpansion for a gzip body), capped by
// limit, else limit. A small body therefore holds a small share of the gate.
func Reservation(r *http.Request, limit int64) int64 {
	if r.ContentLength <= 0 {
		return limit
	}

	n := r.ContentLength
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Encoding")), "gzip") {
		// The declared length is the client's claim. Cap it before the
		// multiplication, so a huge value cannot wrap to a negative number.
		if n > limit/gzipExpansion {
			return limit
		}

		n *= gzipExpansion
	}

	return min(n, limit)
}

// StreamReservation returns the bytes a body that streams reserves: the
// declared length when the request carries a small one, else StreamCost. A
// small upload must not hold the full fixed cost, or ordinary parallel
// uploads would meet 503 at once.
func StreamReservation(r *http.Request) int64 {
	if r.ContentLength > 0 {
		return min(r.ContentLength, StreamCost)
	}

	return StreamCost
}

// SetRetryAfter sets the Retry-After header of the 503 that a body answers
// when the gate is full. The adapter writes the status and the error body in
// its own shape.
func SetRetryAfter(w http.ResponseWriter) {
	w.Header().Set("Retry-After", RetryAfterSeconds)
}

// SetRetryAfterJitter sets the Retry-After header of a 503 that a lease
// growth refusal answers to a random whole number of seconds from 1 to 3, so
// a burst of refused uploads does not retry at once. When the random source
// fails it answers the fixed delay.
func SetRetryAfterJitter(w http.ResponseWriter) {
	limit := big.NewInt(retryAfterJitterBound)

	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		SetRetryAfter(w)

		return
	}

	w.Header().Set("Retry-After", strconv.FormatInt(n.Int64()+retryAfterJitterBase, 10))
}
