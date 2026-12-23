package pulumi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"opendustpan.org/opendustpan/internal/bodygate"
	"opendustpan.org/opendustpan/pkg/stack"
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
)

var (
	// errBodyBusy reports a body that does not fit in the free part of the gate.
	errBodyBusy = errors.New("no body budget")
	// errBodyBudget reports a body that never fits in the gate.
	errBodyBudget = errors.New("the request needs more memory than --max-body-bytes-in-flight allows")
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
}

// spend charges n bytes. It returns errBodyBusy when they do not fit now, and
// errBodyBudget when they can never fit.
func (b *bodyBudget) spend(n int64) error {
	b.spent += n

	short := b.spent - b.lease.Held()
	if short <= 0 || b.lease.Grow(short) {
		return nil
	}

	if b.spent > b.lease.Capacity() {
		return fmt.Errorf("%w: %w: %d bytes", stack.ErrTooLarge, errBodyBudget, b.lease.Capacity())
	}

	return errBodyBusy
}

// budgetReader charges each byte that it reads.
type budgetReader struct {
	r      io.Reader
	budget *bodyBudget
}

func (b *budgetReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if n > 0 {
		if spendErr := b.budget.spend(int64(n)); spendErr != nil {
			return 0, spendErr
		}
	}

	return n, err //nolint:wrapcheck // Transparent wrapper: callers must see io.EOF unchanged.
}

// bodyDecoder reads one JSON object value by value, so that a list stops at
// its limit and not after the whole list is in memory.
type bodyDecoder struct {
	json   *json.Decoder
	budget *bodyBudget
}

// decodeBody runs decode on the body of r. The body has at most limit bytes,
// also after the decompression, and one JSON value. On a failure it writes the
// answer and returns false. The caller runs the returned release after it used
// the values, so that the reservation covers the work on them.
func (h *Handler) decodeBody(
	w http.ResponseWriter, r *http.Request, limit int64, decode func(*bodyDecoder) error,
) (func(), bool) {
	lease, ok := bodygate.NewLease(h.gate, bodygate.Reservation(r, limit))
	if !ok {
		h.writeBusy(w, r)

		return nil, false
	}

	if !h.decodeCharged(w, r, limit, lease, decode) {
		lease.Release()

		return nil, false
	}

	return lease.Release, true
}

func (h *Handler) decodeCharged(
	w http.ResponseWriter, r *http.Request, limit int64, lease *bodygate.Lease, decode func(*bodyDecoder) error,
) bool {
	counted, release, ok := h.largeReader(w, r, limit)
	if !ok {
		return false
	}

	defer release()

	budget := &bodyBudget{lease: lease, spent: 0}
	d := &bodyDecoder{json: json.NewDecoder(&budgetReader{r: counted, budget: budget}), budget: budget}

	err := decode(d)
	if counted.n > limit || isMaxBytes(err) {
		err = errBodyTooLong
	}

	if err == nil {
		// The whole body must be one JSON value, as Unmarshal requires.
		var extra json.RawMessage
		if extraErr := d.json.Decode(&extra); !errors.Is(extraErr, io.EOF) {
			err = fmt.Errorf("%w: more than one value", errInvalidBody)
		}

		// Spaces after the value count too.
		if counted.n > limit {
			err = errBodyTooLong
		}
	}

	if err == nil {
		return true
	}

	// The client decides how long the rest of its body takes, so the reservation
	// ends first.
	lease.Release()
	h.refuseBody(w, r, limit, err)

	return false
}

// refuseBody writes the answer for a body that decodeCharged does not accept.
func (h *Handler) refuseBody(w http.ResponseWriter, r *http.Request, limit int64, err error) {
	// A client that still sends when the answer comes can get a reset connection
	// and not the answer. So read the rest of the body, at most limit bytes, and
	// keep none of it.
	if !errors.Is(err, errBodyTooLong) {
		//nolint:errcheck // The answer is a refusal in each case, and a client that is gone reads none.
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, limit))
	}

	switch {
	case errors.Is(err, errBodyTooLong):
		h.writeTooLarge(w, r, limit)
	case errors.Is(err, errBodyBusy):
		h.writeBusy(w, r)
	case errors.Is(err, errListTooLong), errors.Is(err, errBodyBudget):
		h.writeError(r.Context(), w, err)
	default:
		h.writeInvalidBody(r.Context(), w)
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
			var skipped json.RawMessage
			if err := d.json.Decode(&skipped); err != nil {
				return false, fmt.Errorf("read a field: %w", err)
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
			return nil, fmt.Errorf("%w: the limit is %d", errListTooLong, limit)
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
