package servertext

import (
	"bytes"
	"fmt"
	"io"
	"sync"
)

// Writer is an io.Writer that removes the credentials of a filter from what a
// command prints. It writes each complete line at once and keeps the last,
// incomplete line until its end or until Flush, so that two writes cannot
// split a credential.
type Writer struct {
	next   io.Writer
	filter *Filter
	rest   []byte
	mu     sync.Mutex
}

// NewWriter returns a Writer of filter before next.
func NewWriter(next io.Writer, filter *Filter) *Writer {
	return &Writer{next: next, filter: filter, rest: nil, mu: sync.Mutex{}}
}

// Write implements io.Writer.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.rest = append(w.rest, p...)

	if err := w.send(bytes.LastIndexByte(w.rest, '\n') + 1); err != nil {
		return 0, err
	}

	return len(p), nil
}

// Flush writes the incomplete last line.
func (w *Writer) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.send(len(w.rest))
}

// send writes the first n bytes of the kept text.
func (w *Writer) send(n int) error {
	if n == 0 {
		return nil
	}

	text := w.filter.Redact(string(w.rest[:n]))
	w.rest = append(w.rest[:0], w.rest[n:]...)

	if _, err := io.WriteString(w.next, text); err != nil {
		return fmt.Errorf("write the output: %w", err)
	}

	return nil
}
