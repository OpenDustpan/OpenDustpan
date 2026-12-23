package pulumi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"opendustpan.org/opendustpan/internal/bodygate"
)

const (
	// listValueCost is what one value of a list reserves in the gate, above its
	// own bytes: the slices that hold the value and its result, and the smallest
	// allocation of each. In a measurement, 3,000,000 empty values took 165
	// bytes each from the decode to the answer.
	listValueCost = 256
	// maxEventsPerBatch bounds the values of one engine event batch. The CLI
	// sends at most 50 events in one call.
	maxEventsPerBatch = 10_000
	// refusedBodyTime is how long the server reads the rest of a refused body.
	refusedBodyTime = 10 * time.Second
)

var (
	// errBodyBudget reports a body that never fits in the gate.
	errBodyBudget = errors.New("the request needs more memory than --max-body-bytes-in-flight allows")
	// errAnswered reports a body whose answer is already written.
	errAnswered = errors.New("the answer is written")
	// errBodyTooLong reports a body with more bytes than its limit.
	errBodyTooLong = errors.New("the body is too large")
	// errListTooLong reports a list with more values than its limit.
	errListTooLong = errors.New("the list has too many values")
)

// bodyBudget charges the memory of one request body to the gate while the
// handler reads it. The length that the client declares is only the first
// reservation: a compressed body can grow far above it, and a list of short
// values needs more memory than its text.
type bodyBudget struct {
	lease *bodygate.Lease
	spent int64
	// tooLarge is the error of the domain for a body that never fits.
	tooLarge error
}

// bodyRefusalError is a refusal whose text the client gets as it is.
type bodyRefusalError struct{ err error }

func (b *bodyRefusalError) Error() string { return b.err.Error() }

func (b *bodyRefusalError) Unwrap() error { return b.err }

// Write charges the bytes of p and keeps none, so that an io.TeeReader charges
// each byte that it reads.
func (b *bodyBudget) Write(p []byte) (int, error) {
	if err := b.spend(int64(len(p))); err != nil {
		return 0, err
	}

	return len(p), nil
}

// spend charges n bytes. It returns the error of the lease when they do not
// fit now, and errBodyBudget when they can never fit.
func (b *bodyBudget) spend(n int64) error {
	b.spent += n

	short := b.spent - b.lease.Held()
	if short <= 0 {
		return nil
	}

	err := b.lease.Charge(short)
	if err == nil {
		return nil
	}

	if b.spent > b.lease.Capacity() {
		return &bodyRefusalError{fmt.Errorf("%w: %w: %d bytes", b.tooLarge, errBodyBudget, b.lease.Capacity())}
	}

	return fmt.Errorf("reserve memory for the body: %w", err)
}

// bodyDecoder reads one JSON object value by value, so that a list stops at
// its limit and not after the whole list is in memory.
type bodyDecoder struct {
	json *json.Decoder
	// raw is the body for a route that keeps its text. Such a route reads raw to
	// its end and does not use json.
	raw    io.Reader
	budget *bodyBudget
}

// bodyRoute is what one route does with a large body.
type bodyRoute[T any] struct {
	// owner is the subject of the caller. The part of the gate that one caller
	// gets depends on it.
	owner string
	// limit is the most bytes of the body, also after the decompression.
	limit int64
	// tooLarge is the error of the domain for a body that needs too much.
	tooLarge error
	decode   func(*bodyDecoder) (T, error)
	// use gets the value of a body that decode accepts. The reservation of the
	// memory ends after it.
	use func(T)
}

// serveBody decodes the body of r, which must be one JSON value, and gives the
// value to route.use. It answers each other body itself.
//
// It owns the reservation, so no route can forget its release. route.use gets no
// value of a refused body, so none stays in memory while a slow client sends the
// rest.
func serveBody[T any](h *Handler, w http.ResponseWriter, r *http.Request, route bodyRoute[T]) {
	lease, err := h.gate.Open(w, r, route.owner, bodygate.Reservation(r, route.limit))
	if err != nil {
		h.writeBusy(w, r, err)

		return
	}

	defer lease.Release()

	value, err := decodeCharged(h, w, r, lease, route)

	switch {
	case errors.Is(err, errAnswered):
	case err != nil:
		// The client decides how long the rest of its body takes, so the
		// reservation ends first.
		lease.Release()
		h.refuseBody(w, r, lease, route.limit, err)
	default:
		route.use(value)
	}
}

// decodeCharged decodes the body under lease. With an error it returns no value.
func decodeCharged[T any](
	h *Handler, w http.ResponseWriter, r *http.Request, lease *bodygate.Lease, route bodyRoute[T],
) (T, error) {
	var none T

	counted, release, ok := h.largeReader(w, r, route.limit)
	if !ok {
		return none, errAnswered
	}

	defer release()

	budget := &bodyBudget{lease: lease, spent: 0, tooLarge: route.tooLarge}
	charged := io.TeeReader(counted, budget)
	d := &bodyDecoder{json: json.NewDecoder(charged), raw: charged, budget: budget}

	value, err := route.decode(d)
	if err == nil {
		err = d.end()
	}

	// Spaces after the value count too.
	if counted.n > route.limit || isMaxBytes(err) {
		return none, errBodyTooLong
	}

	if err != nil {
		return none, err
	}

	return value, nil
}

// end checks that nothing comes after the value, as Unmarshal does.
func (d *bodyDecoder) end() error {
	if _, err := d.json.Token(); !errors.Is(err, io.EOF) {
		if err == nil || isSyntax(err) {
			return fmt.Errorf("%w: more than one value", errInvalidBody)
		}

		return fmt.Errorf("read the end of the body: %w", err)
	}

	return nil
}

func isSyntax(err error) bool {
	_, ok := errors.AsType[*json.SyntaxError](err)

	return ok
}

// refuseBody writes the answer for a body that decodeCharged does not accept.
func (h *Handler) refuseBody(
	w http.ResponseWriter, r *http.Request, lease *bodygate.Lease, limit int64, err error,
) {
	// The rest of the body can be slow too. That is not the reason of the refusal.
	slow := lease.Slow()

	// A client that still sends when the answer comes can get a reset connection
	// and not the answer. So read the rest of the body, at most limit bytes and
	// for a short time, and keep none of it.
	if !errors.Is(err, errBodyTooLong) {
		lease.FinishBy(time.Now().Add(refusedBodyTime))
		h.discardBody(r, limit)
	}

	refusal, refused := errors.AsType[*bodyRefusalError](err)

	switch {
	case errors.Is(err, errBodyTooLong):
		h.writeTooLarge(w, r, limit)
	case errors.Is(err, bodygate.ErrFull):
		h.writeBusy(w, r, bodygate.ErrFull)
	case errors.Is(err, bodygate.ErrOwnerFull):
		h.writeBusy(w, r, bodygate.ErrOwnerFull)
	case slow:
		h.writeBusy(w, r, bodygate.ErrSlow)
	case refused:
		h.writeError(r.Context(), w, refusal)
	default:
		h.writeInvalidBody(r.Context(), w)
	}
}

// discardBody reads at most limit bytes of the body. The answer is a refusal in
// each case, so a failure here changes nothing.
func (h *Handler) discardBody(r *http.Request, limit int64) {
	if _, err := io.Copy(io.Discard, io.LimitReader(r.Body, limit)); err != nil {
		h.logger.DebugContext(r.Context(), "the rest of a refused body did not arrive")
	}
}

// field reads the object of the body and runs read on the value of the field
// name. It skips each other field. It reports false when the object has no such
// field. It returns an error that wraps errInvalidBody for a body that is not an
// object or has the field twice.
func (d *bodyDecoder) field(name string, read func() error) (bool, error) {
	if err := d.delim('{'); err != nil {
		return false, err
	}

	found := false

	for d.json.More() {
		key, err := d.json.Token()
		if err != nil {
			return false, fmt.Errorf("read a field name: %w", err)
		}

		if key != name {
			if err := d.skip(); err != nil {
				return false, err
			}

			continue
		}

		if found {
			return false, fmt.Errorf("%w: %q is there twice", errInvalidBody, name)
		}

		found = true

		if err := read(); err != nil {
			return false, err
		}
	}

	if err := d.delim('}'); err != nil {
		return false, err
	}

	return found, nil
}

// skip reads one value and keeps no part of it. encoding/json limits its levels.
func (d *bodyDecoder) skip() error {
	for depth := 0; ; {
		tok, err := d.json.Token()
		if err != nil {
			return fmt.Errorf("read a field: %w", err)
		}

		switch tok {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		default:
		}

		if depth == 0 {
			return nil
		}
	}
}

func (d *bodyDecoder) delim(want json.Delim) error {
	tok, err := d.json.Token()
	if err != nil {
		return fmt.Errorf("read %s: %w", want, err)
	}

	if tok != want {
		return fmt.Errorf("%w: expected %s", errInvalidBody, want)
	}

	return nil
}

// readList reads the list at the current position, with at most limit values.
// It charges each value before it reads it. A null gives nil, and an empty list
// gives an empty slice.
func readList[T any](d *bodyDecoder, limit int) ([]T, error) {
	tok, err := d.json.Token()
	if err != nil {
		return nil, fmt.Errorf("read a list: %w", err)
	}

	if tok == nil {
		return nil, nil
	}

	if tok != json.Delim('[') {
		return nil, fmt.Errorf("%w: expected a list", errInvalidBody)
	}

	values := []T{}

	for d.json.More() {
		if len(values) == limit {
			return nil, &bodyRefusalError{
				fmt.Errorf("%w: %w: the limit is %d", d.budget.tooLarge, errListTooLong, limit),
			}
		}

		if err := d.budget.spend(listValueCost); err != nil {
			return nil, err
		}

		var value T
		if err := d.json.Decode(&value); err != nil {
			return nil, fmt.Errorf("read value %d of a list: %w", len(values), err)
		}

		values = append(values, value)
	}

	if err := d.delim(']'); err != nil {
		return nil, err
	}

	return values, nil
}
