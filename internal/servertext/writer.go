package servertext

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sync"
)

// Writer is an io.Writer that removes the credentials of a filter from what a
// command prints. It writes each complete line at once and keeps the last,
// incomplete line until its end or until Flush, so that two writes cannot
// split a credential. A credential with a line break in it can pass when two
// writes hold its parts. Two writers must not share a filter, because Hide
// changes it.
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

// writersKey is the context key of the writers of a command.
type writersKey struct{}

// WithWriters returns a context that lets Hide reach the writers of a command.
func WithWriters(ctx context.Context, writers ...*Writer) context.Context {
	return context.WithValue(ctx, writersKey{}, writers)
}

// Hide adds access tokens to the filter of each writer in ctx. Each
// function that loads the admin tokens calls it. With no writer in ctx, it does nothing.
func Hide(ctx context.Context, tokens ...string) {
	writers, ok := ctx.Value(writersKey{}).([]*Writer)
	if !ok {
		return
	}

	for _, w := range writers {
		w.mu.Lock()

		for _, token := range tokens {
			w.filter.add(schemeBearer, token)
		}

		w.mu.Unlock()
	}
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
