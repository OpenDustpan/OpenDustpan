package tfe

import (
	"errors"
	"io"
	"net/http"
	"testing"
	"time"
)

// deadlineWriter is a response writer that keeps the read deadline that it
// gets and answers err.
type deadlineWriter struct {
	http.ResponseWriter

	read time.Time
	err  error
}

func (w *deadlineWriter) SetReadDeadline(t time.Time) error {
	w.read = t

	return w.err
}

// TestNotFoundWriterPassesTheReadDeadline checks that a deadline of a handler goes
// through the wrapper. A wrapper that hides it turns the deadline off.
func TestNotFoundWriterPassesTheReadDeadline(t *testing.T) {
	t.Parallel()

	want := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	for _, wantErr := range []error{nil, io.ErrClosedPipe} {
		below := &deadlineWriter{ResponseWriter: nil, read: time.Time{}, err: wantErr}
		w := &notFoundWriter{ResponseWriter: below, notFound: false, registry: false}

		err := http.NewResponseController(w).SetReadDeadline(want)
		if !errors.Is(err, wantErr) || !below.read.Equal(want) {
			t.Errorf("SetReadDeadline = %v with the deadline %v below, want %v and %v", err, below.read, wantErr, want)
		}
	}
}
