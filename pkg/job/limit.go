package job

import (
	"fmt"

	"opendustpan.org/opendustpan/pkg/namespace"
)

const (
	// OpenLimitUnit names the limit of MaxOpenPerUnit jobs for one unit.
	OpenLimitUnit = "unit"
	// OpenLimitNamespace names the limit of MaxOpenPerNamespace jobs for one
	// namespace.
	OpenLimitNamespace = "namespace"
)

// LimitError reports which limit of open jobs refused a start. It wraps
// ErrLimit. CheckUnitOpen and CheckNamespaceOpen make one, and it then names a
// limit that is full. The zero value names no limit.
type LimitError struct {
	limit   string
	max     int
	message string
}

// CheckUnitOpen returns a *LimitError when a unit with count open jobs can
// take no other job.
func CheckUnitOpen(unitID string, count int) error {
	return checkOpen(OpenLimitUnit, unitID, count, MaxOpenPerUnit)
}

// CheckNamespaceOpen returns a *LimitError when a namespace with count open
// jobs can take no other job.
func CheckNamespaceOpen(ns namespace.Name, count int) error {
	return checkOpen(OpenLimitNamespace, string(ns), count, MaxOpenPerNamespace)
}

func checkOpen(limit, name string, count, most int) error {
	if count < most {
		return nil
	}

	return &LimitError{
		limit:   limit,
		max:     most,
		message: fmt.Sprintf("%v: %s %s has %d open jobs", ErrLimit, limit, name, count),
	}
}

// Limit returns OpenLimitUnit or OpenLimitNamespace.
func (e *LimitError) Limit() string { return e.limit }

// Max returns the most open jobs that the limit allows.
func (e *LimitError) Max() int { return e.max }

// Error returns the refusal with the observed count.
func (e *LimitError) Error() string { return e.message }

// Unwrap returns ErrLimit.
func (e *LimitError) Unwrap() error { return ErrLimit }
