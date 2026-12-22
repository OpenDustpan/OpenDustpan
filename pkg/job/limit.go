package job

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/namespace"
)

// LimitError reports which open job limit refused a start. It wraps ErrLimit.
type LimitError struct {
	scope   string
	max     int
	message string
}

// NewUnitLimitError reports the open job count of a full unit.
func NewUnitLimitError(unitID string, count int) *LimitError {
	return &LimitError{
		scope:   "unit",
		max:     MaxOpenPerUnit,
		message: fmt.Sprintf("%v: unit %s has %d open jobs", ErrLimit, unitID, count),
	}
}

// NewNamespaceLimitError reports the open job count of a full namespace.
func NewNamespaceLimitError(ns namespace.Name, count int) *LimitError {
	return &LimitError{
		scope:   "namespace",
		max:     MaxOpenPerNamespace,
		message: fmt.Sprintf("%v: namespace %s has %d open jobs", ErrLimit, ns, count),
	}
}

// Scope returns "unit" or "namespace".
func (e *LimitError) Scope() string { return e.scope }

// Max returns the configured maximum number of open jobs in the scope.
func (e *LimitError) Max() int { return e.max }

// Error returns the refusal with the observed count.
func (e *LimitError) Error() string { return e.message }

// Unwrap returns ErrLimit.
func (e *LimitError) Unwrap() error { return ErrLimit }
