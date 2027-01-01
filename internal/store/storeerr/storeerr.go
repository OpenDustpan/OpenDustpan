// Package storeerr is the one error type that the SQL adapters use for a
// database that does not answer. The type wraps namespace.ErrUnavailable, so
// the HTTP adapters answer 503 with Retry-After, and it keeps the driver
// error for errors.As and for the log. Its text has no driver text.
package storeerr

import (
	"context"
	"errors"
	"fmt"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// Class names why the database does not answer. The value is fixed text.
type Class string

// The classes of a database that does not answer.
const (
	// ConnectionFailed means that the adapter could not connect, or lost the
	// connection.
	ConnectionFailed Class = "connection failed"
	// Shutdown means that the database server stops or restarts.
	Shutdown Class = "server is shutting down"
	// ReadOnly means that the database refuses writes, for example after a
	// failover to a replica.
	ReadOnly Class = "database is read-only"
	// Capacity means that the database server refuses a new session for now,
	// because it has no free one.
	Capacity Class = "database has no free session"
	// Busy means that the database file stayed locked for the whole busy bound.
	Busy Class = "database is busy"
	// StatementTimeout means that the server ended a statement at its
	// statement timeout.
	StatementTimeout Class = "statement timeout"
	// TransactionTimeout means that the database ended the transaction at
	// its time limit. A shorter operator limit can expire while a write
	// waits for its namespace. Nothing of the write is stored.
	TransactionTimeout Class = "transaction timeout"
)

// Unreachable reports whether class means that the database cannot be
// reached, not that it is slow or full.
func (c Class) Unreachable() bool {
	return c == ConnectionFailed || c == Shutdown || c == ReadOnly
}

// Error is a database that does not answer.
type Error struct {
	class Class
	cause error
}

// New returns an Error of class with the driver error cause.
func New(class Class, cause error) *Error {
	return &Error{class: class, cause: cause}
}

// Error returns the fixed text of the sentinel and the class, never the
// driver text.
func (e *Error) Error() string {
	return namespace.ErrUnavailable.Error() + ": " + string(e.class)
}

// Class returns why the database does not answer.
func (e *Error) Class() Class {
	return e.class
}

// Unwrap returns namespace.ErrUnavailable and the driver error, and also
// namespace.ErrUnreachable for a class that means that the database cannot be
// reached.
func (e *Error) Unwrap() []error {
	if e.class.Unreachable() {
		return []error{namespace.ErrUnavailable, namespace.ErrUnreachable, e.cause}
	}

	return []error{namespace.ErrUnavailable, e.cause}
}

// Sentinel returns sentinel, and also err when err is a database that does not
// answer. A store port that has its own failure sentinel uses it, so that its
// callers keep the sentinel and the APIs still answer 503 for a lost database.
func Sentinel(sentinel, err error) error {
	if Is(err) {
		return fmt.Errorf("%w: %w", sentinel, err)
	}

	return sentinel
}

// Is reports whether err already is an Error, so that an adapter does not
// translate twice.
func Is(err error) bool {
	var target *Error

	return errors.As(err, &target)
}

// stepError is a failed step of an adapter. Its text names the step and keeps
// the text of the cause, and its chain holds only the sentinels that a caller
// may act on, never the error of the driver.
type stepError struct {
	step     string
	text     string
	sentinel error
}

// Error returns the step and the text of the cause.
func (e *stepError) Error() string {
	return e.step + ": " + e.text
}

// Unwrap returns the sentinel that the step keeps, or nothing.
func (e *stepError) Unwrap() error {
	return e.sentinel
}

// Step returns the error of a failed step of an adapter for a caller. A nil
// cause gives nil. A database that does not answer (see Is) keeps its type,
// so the APIs answer 503. A canceled or expired context keeps its sentinel
// (context.Canceled or context.DeadlineExceeded). Any other cause, such as a
// driver error, goes into the text of the result and not into its chain, so
// no caller can match the type of a driver with errors.As.
func Step(step string, err error) error {
	if err == nil {
		return nil
	}

	if Is(err) {
		return fmt.Errorf("%s: %w", step, err)
	}

	return &stepError{step: step, text: err.Error(), sentinel: contextSentinel(err)}
}

// contextSentinel returns the context error that err holds, or nil.
func contextSentinel(err error) error {
	for _, c := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, c) {
			return c
		}
	}

	return nil
}
